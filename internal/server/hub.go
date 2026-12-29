package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/coder/websocket"

	"github.com/eddyv73/termchat/internal/proto"
)

// conn is one live WebSocket. Outbound frames go through a bounded queue
// drained by its own goroutine, so one slow client never blocks the rest.
type conn struct {
	ws      *websocket.Conn
	user    proto.User // Admin/Disabled are kept current under Server.mu
	session int64
	out     chan []byte
	cancel  context.CancelFunc

	// Guarded by Server.mu. A dead connection is out of Server.conns: it
	// receives no more events and its commands are ignored.
	dead bool
	// bye is closed (after byeReason is set) to make writeLoop flush the
	// queue and close the socket from the server side.
	bye       chan struct{}
	byeReason string
}

// enqueue never blocks. A client whose queue is full is too far behind to
// catch up; it is disconnected and will resync when it reconnects.
func (c *conn) enqueue(frame []byte) {
	select {
	case c.out <- frame:
	default:
		c.cancel()
	}
}

func (c *conn) writeLoop(ctx context.Context) {
	ping := time.NewTicker(wsPingInterval)
	defer ping.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.bye:
			c.sayBye(ctx)
			return
		case frame := <-c.out:
			wctx, cancel := context.WithTimeout(ctx, wsWriteTimeout)
			err := c.ws.Write(wctx, websocket.MessageText, frame)
			cancel()
			if err != nil {
				c.cancel()
				return
			}
		case <-ping.C:
			pctx, cancel := context.WithTimeout(ctx, wsWriteTimeout)
			err := c.ws.Ping(pctx)
			cancel()
			if err != nil {
				c.cancel()
				return
			}
		}
	}
}

// sayBye sends what is still queued (the reply to the command that ended
// the session, typically) and then closes the socket with a policy-violation
// status, which tells the client its session is over.
func (c *conn) sayBye(ctx context.Context) {
	defer c.cancel()
	for {
		select {
		case frame := <-c.out:
			wctx, cancel := context.WithTimeout(ctx, wsWriteTimeout)
			err := c.ws.Write(wctx, websocket.MessageText, frame)
			cancel()
			if err != nil {
				return
			}
			continue
		default:
		}
		break
	}
	c.ws.Close(websocket.StatusPolicyViolation, c.byeReason)
}

// pack serializes one frame. Payload types are all plain structs, so a
// marshal failure is a programming error.
func pack(typ, ref string, data any) []byte {
	env, err := proto.Pack(typ, ref, data)
	if err != nil {
		panic(err)
	}
	b, err := json.Marshal(env)
	if err != nil {
		panic(err)
	}
	return b
}

// ---- fan-out; callers hold s.mu ----

func (s *Server) online(user int64) bool { return len(s.conns[user]) > 0 }

func (s *Server) broadcast(frame []byte) {
	for _, set := range s.conns {
		for c := range set {
			c.enqueue(frame)
		}
	}
}

func (s *Server) sendUser(user int64, frame []byte) {
	for c := range s.conns[user] {
		c.enqueue(frame)
	}
}

// toMembers sends an event to every connection of every member of conv.
// The origin connection, if any, gets the same event carrying ref.
func (s *Server) toMembers(conv int64, typ string, data any, origin *conn, ref string) {
	ids, err := s.memberIDs(conv)
	if err != nil {
		s.log.Printf("error interno: miembros de %d: %v", conv, err)
		return
	}
	plain := pack(typ, "", data)
	for _, id := range ids {
		for c := range s.conns[id] {
			if c == origin && ref != "" {
				c.enqueue(pack(typ, ref, data))
			} else {
				c.enqueue(plain)
			}
		}
	}
}

// notifyConv sends each online member its own view of conv (EvConv), which
// refreshes member counts. The origin connection gets it with ref.
func (s *Server) notifyConv(conv int64, origin *conn, ref string) {
	ids, err := s.memberIDs(conv)
	if err != nil {
		s.log.Printf("error interno: miembros de %d: %v", conv, err)
		return
	}
	for _, id := range ids {
		if !s.online(id) {
			continue
		}
		view, err := s.convView(conv, id)
		if err != nil {
			s.log.Printf("error interno: vista de %d: %v", conv, err)
			continue
		}
		plain := pack(proto.EvConv, "", view)
		for c := range s.conns[id] {
			if c == origin && ref != "" {
				c.enqueue(pack(proto.EvConv, ref, view))
			} else {
				c.enqueue(plain)
			}
		}
	}
}

// ---- connection lifecycle ----

func (s *Server) handleWS(w http.ResponseWriter, r *http.Request) {
	ses, e := s.authUser(r, false)
	if e != nil {
		writeErr(w, e)
		return
	}
	u := ses.User
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept already answered the client
	}
	defer ws.CloseNow()
	ws.SetReadLimit(wsReadLimit)

	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	c := &conn{ws: ws, user: u, session: ses.ID, out: make(chan []byte, wsQueueLen), cancel: cancel, bye: make(chan struct{})}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		ws.Close(websocket.StatusGoingAway, "el servidor se está apagando")
		return
	}
	// The session may have been revoked, or the user's flags changed,
	// between the HTTP check and this point; under the lock it is final.
	fresh, alive, err := s.sessionUser(ses.ID)
	if err != nil || !alive {
		s.mu.Unlock()
		if err != nil {
			s.log.Printf("error interno: sesión de %s: %v", u.Name, err)
			ws.Close(websocket.StatusInternalError, "error interno")
		} else {
			ws.Close(websocket.StatusPolicyViolation, "La sesión fue cerrada.")
		}
		return
	}
	u = fresh
	c.user = u
	first := !s.online(u.ID)
	if s.conns[u.ID] == nil {
		s.conns[u.ID] = make(map[*conn]struct{})
	}
	s.conns[u.ID][c] = struct{}{}
	ready, err := s.buildReady(u)
	if err != nil {
		c.dead = true
		s.dropConn(c)
		s.mu.Unlock()
		s.log.Printf("error interno: ready para %s: %v", u.Name, err)
		ws.Close(websocket.StatusInternalError, "error interno")
		return
	}
	// EvReady is queued before anything else can reach this connection.
	c.enqueue(pack(proto.EvReady, "", ready))
	if first {
		s.broadcastExcept(c, pack(proto.EvPresence, "", proto.PresenceData{User: u.ID, Online: true}))
	}
	s.wg.Add(1)
	s.mu.Unlock()
	defer s.wg.Done()

	go c.writeLoop(ctx)

	for {
		typ, data, err := ws.Read(ctx)
		if err != nil {
			break
		}
		if typ != websocket.MessageText {
			c.enqueue(pack(proto.EvError, "", proto.ErrorData{Code: proto.ErrBadRequest, Message: "Solo se aceptan tramas de texto."}))
			continue
		}
		var env proto.Envelope
		if err := json.Unmarshal(data, &env); err != nil || env.Type == "" {
			c.enqueue(pack(proto.EvError, "", proto.ErrorData{Code: proto.ErrBadRequest, Message: "Trama inválida."}))
			continue
		}
		s.dispatch(c, env)
	}

	cancel()
	s.mu.Lock()
	s.removeConn(c)
	s.mu.Unlock()
	if errors.Is(s.ctx.Err(), context.Canceled) {
		ws.Close(websocket.StatusGoingAway, "el servidor se está apagando")
	}
}

// removeConn takes c out of the live set and announces the user offline when
// it was their last connection. Safe to call twice. Callers hold s.mu.
func (s *Server) removeConn(c *conn) {
	if c.dead {
		return
	}
	c.dead = true
	s.dropConn(c)
	if !s.online(c.user.ID) {
		s.broadcast(pack(proto.EvPresence, "", proto.PresenceData{User: c.user.ID, Online: false}))
	}
}

// closeConn ends a connection from the server side: no more events reach
// it, and its socket is closed once the frames already queued are written.
// Callers hold s.mu.
func (s *Server) closeConn(c *conn, reason string) {
	if c.dead {
		return
	}
	s.removeConn(c)
	c.byeReason = reason
	close(c.bye)
}

// sessionUser returns the user of a session that is still valid and allowed
// to use the chat.
func (s *Server) sessionUser(id int64) (proto.User, bool, error) {
	var u proto.User
	var mustChange bool
	err := s.db.QueryRow(`SELECT u.id, u.name, u.admin, u.disabled, u.must_change FROM sessions s
		JOIN users u ON u.id = s.user_id WHERE s.id = ?`, id).Scan(&u.ID, &u.Name, &u.Admin, &u.Disabled, &mustChange)
	if errors.Is(err, sql.ErrNoRows) {
		return u, false, nil
	}
	if err != nil {
		return u, false, err
	}
	return u, !u.Disabled && !mustChange, nil
}

func (s *Server) dropConn(c *conn) {
	set := s.conns[c.user.ID]
	delete(set, c)
	if len(set) == 0 {
		delete(s.conns, c.user.ID)
	}
}

func (s *Server) broadcastExcept(skip *conn, frame []byte) {
	for _, set := range s.conns {
		for c := range set {
			if c != skip {
				c.enqueue(frame)
			}
		}
	}
}

func (s *Server) buildReady(u proto.User) (proto.ReadyData, error) {
	rd := proto.ReadyData{Me: u, MaxFileBytes: s.maxFile}
	rd.Me.Online = true
	var err error
	if rd.Convs, err = s.convViews(u.ID, `m.user_id IS NOT NULL ORDER BY c.id`); err != nil {
		return rd, err
	}
	if rd.Users, err = s.allUsers(); err != nil {
		return rd, err
	}
	for i := range rd.Users {
		rd.Users[i].Online = s.online(rd.Users[i].ID)
	}
	return rd, nil
}
