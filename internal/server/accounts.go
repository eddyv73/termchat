package server

import (
	"crypto/rand"
	"database/sql"
	"errors"
	"strings"
	"time"

	"github.com/eddyv73/termchat/internal/proto"
)

const (
	// sessionIdle is how long an unused session stays valid.
	sessionIdle = proto.SessionIdleDays * 24 * time.Hour
	// sessionTouch bounds how often a session's last-seen time is written:
	// at most once per interval, however busy the session is.
	sessionTouch = 5 * time.Minute
	// defaultSyncInterval is how often live connections are reconciled with
	// the database (see syncTick). It bounds how long a socket can outlive
	// a change made behind the server's back by the admin CLI.
	defaultSyncInterval = 2 * time.Second
	// passwordPerMin limits password-change attempts per user.
	passwordPerMin = 5
)

// session is an authenticated request or connection.
type session struct {
	ID         int64
	User       proto.User
	MustChange bool // only POST /api/password and /api/logout are allowed
}

var (
	errLastAdmin   = errForbidden("Debe quedar al menos un administrador habilitado en el servidor.")
	errNoSuchUser  = errNotFound("El usuario no existe.")
	errMustChange  = errForbidden("Debes cambiar tu contraseña antes de continuar.")
	errBadSession  = errAuth("Sesión inválida o caducada. Inicia sesión de nuevo.")
	errSelfFlags   = errForbidden("No puedes cambiar tus propios permisos.")
	errNotSrvAdmin = errForbidden("Solo un administrador del servidor puede hacer eso.")
)

// lookupSession resolves a token straight from the database (no cache: a
// revocation takes effect on the very next request). It enforces the idle
// expiry and slides the last-seen time, writing it at most once per
// sessionTouch.
func (s *Server) lookupSession(token, addr string) (session, bool, error) {
	var ses session
	var lastSeen int64
	var oldAddr string
	u := &ses.User
	err := s.db.QueryRow(`SELECT s.id, s.last_seen, s.addr, u.id, u.name, u.admin, u.disabled, u.must_change
		FROM sessions s JOIN users u ON u.id = s.user_id WHERE s.token_hash = ?`, hashToken(token)).
		Scan(&ses.ID, &lastSeen, &oldAddr, &u.ID, &u.Name, &u.Admin, &u.Disabled, &ses.MustChange)
	if errors.Is(err, sql.ErrNoRows) {
		return ses, false, nil
	}
	if err != nil {
		return ses, false, err
	}
	now := s.nowMillis()
	if u.Disabled || now-lastSeen > sessionIdle.Milliseconds() {
		_, err := s.db.Exec(`DELETE FROM sessions WHERE id = ?`, ses.ID)
		return ses, false, err
	}
	if now-lastSeen >= sessionTouch.Milliseconds() || (addr != "" && addr != oldAddr) {
		if _, err := s.db.Exec(`UPDATE sessions SET last_seen = ?, addr = ? WHERE id = ?`, now, addr, ses.ID); err != nil {
			return ses, false, err
		}
	}
	return ses, true, nil
}

func (s *Server) purgeExpiredSessions() error {
	_, err := s.db.Exec(`DELETE FROM sessions WHERE last_seen < ?`, s.nowMillis()-sessionIdle.Milliseconds())
	return err
}

// newSession opens a session for user. The insert itself refuses a disabled
// account, so a login racing with CmdSetDisabled (or the CLI) cannot leave
// a live token behind.
func (s *Server) newSession(q execer, user int64, addr string) (token string, err error) {
	token, th, err := newToken()
	if err != nil {
		return "", err
	}
	now := s.nowMillis()
	res, err := q.Exec(`INSERT INTO sessions(token_hash, user_id, created, last_seen, addr)
		SELECT ?1, ?2, ?3, ?3, ?4 WHERE EXISTS (SELECT 1 FROM users WHERE id = ?2 AND disabled = 0)`,
		th, user, now, addr)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return "", errDisabled()
	}
	return token, nil
}

// listSessions returns the user's sessions, newest first. Callers hold s.mu.
func (s *Server) listSessions(user, current int64) ([]proto.Session, error) {
	now := s.nowMillis()
	rows, err := s.db.Query(`SELECT id, created, last_seen, addr FROM sessions
		WHERE user_id = ? AND last_seen >= ? ORDER BY created DESC, id DESC`, user, now-sessionIdle.Milliseconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	live := make(map[int64]bool)
	for c := range s.conns[user] {
		live[c.session] = true
	}
	out := []proto.Session{}
	for rows.Next() {
		var ses proto.Session
		if err := rows.Scan(&ses.ID, &ses.Created, &ses.LastSeen, &ses.Addr); err != nil {
			return nil, err
		}
		ses.Current = ses.ID == current
		if live[ses.ID] {
			// The stored time lags by up to sessionTouch; a connected
			// session is in use right now.
			ses.LastSeen = now
		}
		out = append(out, ses)
	}
	return out, rows.Err()
}

// ---- account changes shared by the server and the admin CLI ----
//
// These work on the database alone, so the CLI can run them while the
// server is up; the server notices through syncTick.

type accountRow struct {
	proto.User
	MustChange bool
	Sessions   int
}

func dbUserByName(db *sql.DB, name string) (proto.User, error) {
	var u proto.User
	err := db.QueryRow(`SELECT `+userCols+` FROM users WHERE name = ?`, strings.ToLower(strings.TrimSpace(name))).
		Scan(&u.ID, &u.Name, &u.Admin, &u.Disabled)
	if errors.Is(err, sql.ErrNoRows) {
		return u, errNoSuchUser
	}
	return u, err
}

// dbSetAdmin grants or removes the server-admin flag. It refuses to remove
// the last enabled admin.
func dbSetAdmin(db *sql.DB, user int64, on bool) (changed bool, err error) {
	tx, err := db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var admin, disabled bool
	err = tx.QueryRow(`SELECT admin, disabled FROM users WHERE id = ?`, user).Scan(&admin, &disabled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, errNoSuchUser
	}
	if err != nil {
		return false, err
	}
	if admin == on {
		return false, nil
	}
	if !on && !disabled {
		if err := otherEnabledAdmin(tx, user); err != nil {
			return false, err
		}
	}
	if _, err := tx.Exec(`UPDATE users SET admin = ? WHERE id = ?`, on, user); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

// dbSetDisabled disables or re-enables an account. Disabling revokes every
// session; it refuses to disable the last enabled admin.
func dbSetDisabled(db *sql.DB, user int64, on bool) (changed bool, err error) {
	tx, err := db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var admin, disabled bool
	err = tx.QueryRow(`SELECT admin, disabled FROM users WHERE id = ?`, user).Scan(&admin, &disabled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, errNoSuchUser
	}
	if err != nil {
		return false, err
	}
	if disabled == on {
		return false, nil
	}
	if on && admin {
		if err := otherEnabledAdmin(tx, user); err != nil {
			return false, err
		}
	}
	if _, err := tx.Exec(`UPDATE users SET disabled = ? WHERE id = ?`, on, user); err != nil {
		return false, err
	}
	if on {
		if _, err := tx.Exec(`DELETE FROM sessions WHERE user_id = ?`, user); err != nil {
			return false, err
		}
	}
	return true, tx.Commit()
}

func otherEnabledAdmin(q rowQuerier, user int64) error {
	var n int
	if err := q.QueryRow(`SELECT COUNT(*) FROM users WHERE admin = 1 AND disabled = 0 AND id <> ?`, user).Scan(&n); err != nil {
		return err
	}
	if n == 0 {
		return errLastAdmin
	}
	return nil
}

// dbResetPassword installs a temporary password hash, marks the account as
// must-change and revokes every session. It returns how many were revoked.
func dbResetPassword(db *sql.DB, user int64, hash string) (revoked int64, err error) {
	tx, err := db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE users SET pass = ?, must_change = 1 WHERE id = ?`, hash, user)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return 0, errNoSuchUser
	}
	if res, err = tx.Exec(`DELETE FROM sessions WHERE user_id = ?`, user); err != nil {
		return 0, err
	}
	revoked, _ = res.RowsAffected()
	return revoked, tx.Commit()
}

// dbRevokeSessions deletes the user's sessions except one (0 = none kept).
func dbRevokeSessions(q execer, user, except int64) (int64, error) {
	res, err := q.Exec(`DELETE FROM sessions WHERE user_id = ? AND id <> ?`, user, except)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func dbAccounts(db *sql.DB) ([]accountRow, error) {
	rows, err := db.Query(`SELECT u.id, u.name, u.admin, u.disabled, u.must_change,
		(SELECT COUNT(*) FROM sessions s WHERE s.user_id = u.id) FROM users u ORDER BY u.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []accountRow
	for rows.Next() {
		var a accountRow
		if err := rows.Scan(&a.ID, &a.Name, &a.Admin, &a.Disabled, &a.MustChange, &a.Sessions); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// tempPasswordAlphabet avoids look-alike characters (0/O, 1/l/I): the
// password is read aloud or copied by hand.
const tempPasswordAlphabet = "abcdefghjkmnpqrstuvwxyzABCDEFGHJKMNPQRSTUVWXYZ23456789"

// newTempPassword returns a random password like "x7Kq-mN4p-Rt9w-Hc2v"
// (16 characters, about 92 bits).
func newTempPassword() (string, error) {
	const n = 16
	// Rejection sampling keeps the distribution uniform.
	limit := byte(256 - 256%len(tempPasswordAlphabet))
	var b strings.Builder
	buf := make([]byte, 1)
	for count := 0; count < n; {
		if _, err := rand.Read(buf); err != nil {
			return "", err
		}
		if buf[0] >= limit {
			continue
		}
		if count > 0 && count%4 == 0 {
			b.WriteByte('-')
		}
		b.WriteByte(tempPasswordAlphabet[int(buf[0])%len(tempPasswordAlphabet)])
		count++
	}
	return b.String(), nil
}

// ---- live state; callers hold s.mu ----

// closeSessions disconnects the user's sockets whose session matches.
func (s *Server) closeSessions(user int64, match func(session int64) bool, reason string) {
	var hit []*conn
	for c := range s.conns[user] {
		if match == nil || match(c.session) {
			hit = append(hit, c)
		}
	}
	for _, c := range hit {
		s.closeConn(c, reason)
	}
}

// userChanged publishes a change of a user's flags: it updates the user's
// own connections, disconnects a disabled user, tells everyone (EvUser) and,
// when the admin flag moved, refreshes the user's channel views, whose
// Conversation.Admin depends on it.
func (s *Server) userChanged(u proto.User, adminMoved bool) {
	u.Online = false
	s.known[u.ID] = u
	if u.Disabled {
		s.closeSessions(u.ID, nil, "Tu cuenta fue deshabilitada.")
	}
	for c := range s.conns[u.ID] {
		c.user.Admin, c.user.Disabled = u.Admin, u.Disabled
	}
	u.Online = s.online(u.ID)
	s.broadcast(pack(proto.EvUser, "", u))
	if !adminMoved || !u.Online {
		return
	}
	views, err := s.convViews(u.ID, `c.kind = 'channel' AND m.user_id IS NOT NULL ORDER BY c.id`)
	if err != nil {
		s.log.Printf("error interno: canales de %s: %v", u.Name, err)
		return
	}
	for _, v := range views {
		s.sendUser(u.ID, pack(proto.EvConv, "", v))
	}
}

// syncTick reconciles the live connections with the database. Everything
// the server changes itself is applied at once; this catches what the admin
// CLI changes from another process: a revoked session, a disabled account, a
// new admin. It also keeps connected sessions from expiring, since an open
// socket counts as use.
func (s *Server) syncTick() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return
	}
	if len(s.conns) == 0 {
		// Nobody to tell. s.known goes stale; the first tick after someone
		// connects publishes whatever changed meanwhile.
		return
	}
	if err := s.syncSessions(); err != nil {
		s.log.Printf("error interno: revisando sesiones: %v", err)
	}
	if err := s.syncUsers(); err != nil {
		s.log.Printf("error interno: revisando usuarios: %v", err)
	}
}

func (s *Server) syncSessions() error {
	rows, err := s.db.Query(`SELECT id, last_seen FROM sessions`)
	if err != nil {
		return err
	}
	seen := make(map[int64]int64)
	for rows.Next() {
		var id, last int64
		if err := rows.Scan(&id, &last); err != nil {
			rows.Close()
			return err
		}
		seen[id] = last
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	now := s.nowMillis()
	var gone []*conn
	for _, set := range s.conns {
		for c := range set {
			last, ok := seen[c.session]
			switch {
			case !ok:
				gone = append(gone, c)
			case now-last >= sessionTouch.Milliseconds():
				seen[c.session] = now
				if _, err := s.db.Exec(`UPDATE sessions SET last_seen = ? WHERE id = ?`, now, c.session); err != nil {
					return err
				}
			}
		}
	}
	for _, c := range gone {
		s.closeConn(c, "La sesión fue cerrada.")
	}
	return nil
}

func (s *Server) syncUsers() error {
	users, err := s.allUsers()
	if err != nil {
		return err
	}
	for _, u := range users {
		if old, ok := s.known[u.ID]; !ok || old != u {
			s.userChanged(u, old.Admin != u.Admin)
		}
	}
	return nil
}

// loadKnown takes the first snapshot of the user list, at startup.
func (s *Server) loadKnown() error {
	users, err := s.allUsers()
	if err != nil {
		return err
	}
	s.known = make(map[int64]proto.User, len(users))
	for _, u := range users {
		s.known[u.ID] = u
	}
	return nil
}

func (s *Server) syncLoop(every time.Duration) {
	defer s.wg.Done()
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
			s.syncTick()
		}
	}
}

// requireServerAdmin checks the sender's admin flag against the database,
// not the copy made when the socket connected.
func (s *Server) requireServerAdmin(c *conn) error {
	u, ok, err := s.userByID(c.user.ID)
	if err != nil {
		return err
	}
	if !ok || !u.Admin || u.Disabled {
		return errNotSrvAdmin
	}
	return nil
}

// ---- commands ----

func (s *Server) cmdSessions(c *conn, env proto.Envelope) error {
	list, err := s.listSessions(c.user.ID, c.session)
	if err != nil {
		return err
	}
	c.enqueue(pack(proto.EvSessions, env.Ref, proto.SessionsData{Sessions: list}))
	return nil
}

func (s *Server) cmdRevoke(c *conn, env proto.Envelope) error {
	d, err := decode[proto.RevokeData](env)
	if err != nil {
		return err
	}
	const reason = "La sesión fue cerrada desde otro dispositivo."
	if d.Session == 0 {
		if _, err := dbRevokeSessions(s.db, c.user.ID, c.session); err != nil {
			return err
		}
		s.closeSessions(c.user.ID, func(id int64) bool { return id != c.session }, reason)
	} else {
		res, err := s.db.Exec(`DELETE FROM sessions WHERE id = ? AND user_id = ?`, d.Session, c.user.ID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errNotFound("La sesión no existe.")
		}
	}
	list, err := s.listSessions(c.user.ID, c.session)
	if err != nil {
		return err
	}
	// The reply goes out first: when the sender revokes its own session,
	// the connection flushes its queue and then closes.
	c.enqueue(pack(proto.EvSessions, env.Ref, proto.SessionsData{Sessions: list}))
	if d.Session != 0 {
		s.closeSessions(c.user.ID, func(id int64) bool { return id == d.Session }, reason)
	}
	return nil
}

// flagTarget validates the common part of the server-admin commands.
func (s *Server) flagTarget(c *conn, target int64) (proto.User, error) {
	if err := s.requireServerAdmin(c); err != nil {
		return proto.User{}, err
	}
	if target == c.user.ID {
		return proto.User{}, errSelfFlags
	}
	u, ok, err := s.userByID(target)
	if err != nil {
		return u, err
	}
	if !ok {
		return u, errNoSuchUser
	}
	return u, nil
}

func (s *Server) cmdSetAdmin(c *conn, env proto.Envelope) error {
	d, err := decode[proto.SetFlagData](env)
	if err != nil {
		return err
	}
	u, err := s.flagTarget(c, d.User)
	if err != nil {
		return err
	}
	changed, err := dbSetAdmin(s.db, u.ID, d.On)
	if err != nil {
		return err
	}
	if changed {
		u.Admin = d.On
		s.log.Printf("%s cambió admin=%v para %s", c.user.Name, d.On, u.Name)
		s.userChanged(u, true)
	}
	c.enqueue(pack(proto.EvOK, env.Ref, nil))
	return nil
}

func (s *Server) cmdSetDisabled(c *conn, env proto.Envelope) error {
	d, err := decode[proto.SetFlagData](env)
	if err != nil {
		return err
	}
	u, err := s.flagTarget(c, d.User)
	if err != nil {
		return err
	}
	changed, err := dbSetDisabled(s.db, u.ID, d.On)
	if err != nil {
		return err
	}
	if changed {
		u.Disabled = d.On
		s.log.Printf("%s cambió deshabilitado=%v para %s", c.user.Name, d.On, u.Name)
		s.userChanged(u, false)
	}
	c.enqueue(pack(proto.EvOK, env.Ref, nil))
	return nil
}

func (s *Server) cmdResetPassword(c *conn, env proto.Envelope) error {
	d, err := decode[proto.UserRef](env)
	if err != nil {
		return err
	}
	if err := s.requireServerAdmin(c); err != nil {
		return err
	}
	if d.User == c.user.ID {
		return errForbidden("Para tu propia cuenta usa el cambio de contraseña.")
	}
	u, ok, err := s.userByID(d.User)
	if err != nil {
		return err
	}
	if !ok {
		return errNoSuchUser
	}
	temp, err := newTempPassword()
	if err != nil {
		return err
	}
	// Hashing under the state lock stalls the fan-out for a moment; resets
	// are rare and the alternative is a window where the old password and
	// sessions still work after the admin saw the reply.
	s.hashSem <- struct{}{}
	hash, err := hashPassword(s.argon, temp)
	<-s.hashSem
	if err != nil {
		return err
	}
	if _, err := dbResetPassword(s.db, u.ID, hash); err != nil {
		return err
	}
	s.log.Printf("%s restableció la contraseña de %s", c.user.Name, u.Name)
	s.closeSessions(u.ID, nil, "Tu contraseña fue restablecida.")
	c.enqueue(pack(proto.EvTempPassword, env.Ref, proto.TempPasswordData{User: u.ID, Password: temp}))
	return nil
}

// ---- group administration ----

// requireManager is the gate for CmdRename, CmdKick and CmdSetGroupAdmin.
// member reports whether the sender belongs to the conversation (a server
// admin manages channels without joining them).
func (s *Server) requireManager(convID int64, c *conn) (conv convRow, member bool, err error) {
	conv, ok, err := s.convByID(convID)
	if err != nil {
		return conv, false, err
	}
	if !ok {
		return conv, false, errNotFound("La conversación no existe.")
	}
	var groupAdmin bool
	err = s.db.QueryRow(`SELECT admin FROM members WHERE conv_id = ? AND user_id = ?`, convID, c.user.ID).Scan(&groupAdmin)
	switch {
	case err == nil:
		member = true
	case !errors.Is(err, sql.ErrNoRows):
		return conv, false, err
	}
	switch conv.Kind {
	case proto.KindChannel:
		if err := s.requireServerAdmin(c); err != nil {
			return conv, member, errForbidden("Solo un administrador del servidor puede gestionar los canales.")
		}
	case proto.KindGroup:
		if !member {
			return conv, false, errForbidden("No eres miembro de esta conversación.")
		}
		if !groupAdmin {
			return conv, true, errForbidden("Solo un administrador del grupo puede hacer eso.")
		}
	default:
		if !member {
			return conv, false, errForbidden("No eres miembro de esta conversación.")
		}
		return conv, true, errBadRequest("Los mensajes directos no tienen administradores.")
	}
	return conv, member, nil
}

func isGeneral(conv convRow) bool {
	return conv.Kind == proto.KindChannel && conv.Name == proto.GeneralChannel
}

func (s *Server) cmdRename(c *conn, env proto.Envelope) error {
	d, err := decode[proto.RenameData](env)
	if err != nil {
		return err
	}
	conv, member, err := s.requireManager(d.Conv, c)
	if err != nil {
		return err
	}
	if isGeneral(conv) {
		return errForbidden("#general no se puede renombrar.")
	}
	name := strings.ToLower(strings.TrimSpace(d.Name))
	if !convNameRe.MatchString(name) {
		return errBadRequest("El nombre debe tener de 2 a 32 caracteres: a-z, 0-9, _ o -.")
	}
	if name != conv.Name {
		if _, err := s.db.Exec(`UPDATE convs SET name = ? WHERE id = ?`, name, conv.ID); err != nil {
			if isUniqueErr(err) {
				return errConflict("Ya existe un canal con ese nombre.")
			}
			return err
		}
	}
	s.notifyConv(conv.ID, c, env.Ref)
	if !member {
		view, err := s.convView(conv.ID, c.user.ID)
		if err != nil {
			return err
		}
		c.enqueue(pack(proto.EvConv, env.Ref, view))
	}
	return nil
}

func (s *Server) cmdKick(c *conn, env proto.Envelope) error {
	d, err := decode[proto.InviteData](env)
	if err != nil {
		return err
	}
	conv, _, err := s.requireManager(d.Conv, c)
	if err != nil {
		return err
	}
	if isGeneral(conv) {
		return errForbidden("No se puede expulsar a nadie de #general.")
	}
	if d.User == c.user.ID {
		return errBadRequest("No puedes expulsarte; sal de la conversación.")
	}
	res, err := s.db.Exec(`DELETE FROM members WHERE conv_id = ? AND user_id = ?`, conv.ID, d.User)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errNotFound("Ese usuario no es miembro de la conversación.")
	}
	// From here on the user is out: history, files and fan-out all check
	// the members table.
	s.sendUser(d.User, pack(proto.EvConvGone, "", proto.ConvRef{Conv: conv.ID}))
	s.notifyConv(conv.ID, nil, "")
	c.enqueue(pack(proto.EvOK, env.Ref, nil))
	return nil
}

func (s *Server) cmdSetGroupAdmin(c *conn, env proto.Envelope) error {
	d, err := decode[proto.GroupAdminData](env)
	if err != nil {
		return err
	}
	conv, _, err := s.requireManager(d.Conv, c)
	if err != nil {
		return err
	}
	if conv.Kind != proto.KindGroup {
		return errBadRequest("Solo los grupos tienen administradores propios; los canales los gestionan los administradores del servidor.")
	}
	var cur bool
	err = s.db.QueryRow(`SELECT admin FROM members WHERE conv_id = ? AND user_id = ?`, conv.ID, d.User).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		return errNotFound("Ese usuario no es miembro de la conversación.")
	}
	if err != nil {
		return err
	}
	if cur != d.On {
		// The guard is part of the statement, so the group cannot end up
		// without admins whatever else happens.
		res, err := s.db.Exec(`UPDATE members SET admin = ?1 WHERE conv_id = ?2 AND user_id = ?3
			AND (?1 = 1 OR EXISTS (SELECT 1 FROM members x WHERE x.conv_id = ?2 AND x.admin = 1 AND x.user_id <> ?3))`,
			d.On, conv.ID, d.User)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return errForbidden("El grupo debe conservar al menos un administrador.")
		}
		if s.online(d.User) {
			view, err := s.convView(conv.ID, d.User)
			if err != nil {
				return err
			}
			s.sendUser(d.User, pack(proto.EvConv, "", view))
		}
	}
	md, err := s.membersData(conv)
	if err != nil {
		return err
	}
	c.enqueue(pack(proto.EvMembers, env.Ref, md))
	return nil
}

// membersData lists the members of conv and who may manage it.
func (s *Server) membersData(conv convRow) (proto.MembersData, error) {
	md := proto.MembersData{Conv: conv.ID, Users: []proto.User{}}
	rows, err := s.db.Query(`SELECT u.id, u.name, u.admin, u.disabled, m.admin FROM members m
		JOIN users u ON u.id = m.user_id WHERE m.conv_id = ? ORDER BY u.name`, conv.ID)
	if err != nil {
		return md, err
	}
	defer rows.Close()
	for rows.Next() {
		var u proto.User
		var groupAdmin bool
		if err := rows.Scan(&u.ID, &u.Name, &u.Admin, &u.Disabled, &groupAdmin); err != nil {
			return md, err
		}
		if canManage(conv, groupAdmin, u.Admin && !u.Disabled) {
			md.Admins = append(md.Admins, u.ID)
		}
		u.Online = s.online(u.ID)
		md.Users = append(md.Users, u)
	}
	return md, rows.Err()
}

// ensureGroupAdmin promotes the longest-standing member when a group has
// been left without admins.
func ensureGroupAdmin(q execer, conv int64) error {
	_, err := q.Exec(`UPDATE members SET admin = 1 WHERE conv_id = ?1
		AND NOT EXISTS (SELECT 1 FROM members x WHERE x.conv_id = ?1 AND x.admin = 1)
		AND user_id = (SELECT y.user_id FROM members y WHERE y.conv_id = ?1 ORDER BY y.joined, y.user_id LIMIT 1)`, conv)
	return err
}
