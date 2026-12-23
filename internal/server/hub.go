package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/coder/websocket"

	"termchat/internal/proto"
)

// conn is one live WebSocket. Outbound frames go through a bounded queue
// drained by its own goroutine, so one slow client never blocks the rest.
type conn struct {
	ws     *websocket.Conn
	user   proto.User
	out    chan []byte
	cancel context.CancelFunc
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
	u, e := s.authUser(r)
	if e != nil {
		writeErr(w, e)
		return
	}
	ws, err := websocket.Accept(w, r, nil)
	if err != nil {
		return // Accept already answered the client
	}
	defer ws.CloseNow()
	ws.SetReadLimit(wsReadLimit)

	ctx, cancel := context.WithCancel(s.ctx)
	defer cancel()
	c := &conn{ws: ws, user: u, out: make(chan []byte, wsQueueLen), cancel: cancel}

	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		ws.Close(websocket.StatusGoingAway, "el servidor se está apagando")
		return
	}
	first := !s.online(u.ID)
	if s.conns[u.ID] == nil {
		s.conns[u.ID] = make(map[*conn]struct{})
	}
	s.conns[u.ID][c] = struct{}{}
	ready, err := s.buildReady(u)
	if err != nil {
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
	s.dropConn(c)
	if !s.online(u.ID) {
		s.broadcast(pack(proto.EvPresence, "", proto.PresenceData{User: u.ID, Online: false}))
	}
	s.mu.Unlock()
	if errors.Is(s.ctx.Err(), context.Canceled) {
		ws.Close(websocket.StatusGoingAway, "el servidor se está apagando")
	}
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
