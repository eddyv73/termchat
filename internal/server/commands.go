package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"os"
	"strings"

	"github.com/eddyv73/termchat/internal/proto"
)

const (
	maxTextChars   = 4000
	defaultHistory = 50
	maxHistory     = 200
	maxGroupSeed   = 200
)

// dispatch runs one client command under the state lock and reports a
// failure to the sender as EvError carrying the request's Ref.
func (s *Server) dispatch(c *conn, env proto.Envelope) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if c.dead {
		return // its session ended while this frame was in flight
	}
	if err := s.handleCmd(c, env); err != nil {
		ae := s.toAPIErr(err)
		c.enqueue(pack(proto.EvError, env.Ref, proto.ErrorData{Code: ae.Code, Message: ae.Msg}))
	}
}

func (s *Server) handleCmd(c *conn, env proto.Envelope) error {
	switch env.Type {
	case proto.CmdSend:
		return s.cmdSend(c, env)
	case proto.CmdHistory:
		return s.cmdHistory(c, env)
	case proto.CmdChannels:
		return s.cmdChannels(c, env)
	case proto.CmdCreate:
		return s.cmdCreate(c, env)
	case proto.CmdJoin:
		return s.cmdJoin(c, env)
	case proto.CmdLeave:
		return s.cmdLeave(c, env)
	case proto.CmdDM:
		return s.cmdDM(c, env)
	case proto.CmdInvite:
		return s.cmdInvite(c, env)
	case proto.CmdMembers:
		return s.cmdMembers(c, env)
	case proto.CmdTyping:
		return s.cmdTyping(c, env)
	case proto.CmdRead:
		return s.cmdRead(c, env)
	case proto.CmdDelete:
		return s.cmdDelete(c, env)
	case proto.CmdMkInvite:
		return s.cmdMkInvite(c, env)
	case proto.CmdSessions:
		return s.cmdSessions(c, env)
	case proto.CmdRevoke:
		return s.cmdRevoke(c, env)
	case proto.CmdSetAdmin:
		return s.cmdSetAdmin(c, env)
	case proto.CmdSetDisabled:
		return s.cmdSetDisabled(c, env)
	case proto.CmdResetPassword:
		return s.cmdResetPassword(c, env)
	case proto.CmdRename:
		return s.cmdRename(c, env)
	case proto.CmdKick:
		return s.cmdKick(c, env)
	case proto.CmdSetGroupAdmin:
		return s.cmdSetGroupAdmin(c, env)
	case proto.CmdEdit:
		return s.cmdEdit(c, env)
	case proto.CmdSearch:
		return s.cmdSearch(c, env)
	case proto.CmdMute:
		return s.cmdMute(c, env)
	}
	return errBadRequest("Comando desconocido: " + env.Type)
}

func decode[T any](env proto.Envelope) (T, error) {
	var v T
	if len(env.Data) == 0 || json.Unmarshal(env.Data, &v) != nil {
		return v, errBadRequest("Datos inválidos para el comando " + env.Type + ".")
	}
	return v, nil
}

// requireMember is the authorization gate for everything inside a
// conversation.
func (s *Server) requireMember(convID, user int64) (convRow, error) {
	conv, ok, err := s.convByID(convID)
	if err != nil {
		return conv, err
	}
	if !ok {
		return conv, errNotFound("La conversación no existe.")
	}
	member, err := s.isMember(convID, user)
	if err != nil {
		return conv, err
	}
	if !member {
		if conv.Kind == proto.KindChannel {
			return conv, errForbidden("Únete al canal para participar.")
		}
		return conv, errForbidden("No eres miembro de esta conversación.")
	}
	return conv, nil
}

func (s *Server) cmdSend(c *conn, env proto.Envelope) error {
	d, err := decode[proto.SendData](env)
	if err != nil {
		return err
	}
	text, err := cleanText(d.Text)
	if err != nil {
		return err
	}
	if _, err := s.requireMember(d.Conv, c.user.ID); err != nil {
		return err
	}
	if err := s.checkReplyTarget(d.Conv, d.ReplyTo); err != nil {
		return err
	}
	msg, err := s.insertMessage(d.Conv, c.user, text, nil, d.ReplyTo)
	if err != nil {
		return err
	}
	s.toMembers(d.Conv, proto.EvMessage, msg, c, env.Ref)
	return nil
}

func (s *Server) cmdHistory(c *conn, env proto.Envelope) error {
	d, err := decode[proto.HistoryReq](env)
	if err != nil {
		return err
	}
	if _, err := s.requireMember(d.Conv, c.user.ID); err != nil {
		return err
	}
	limit := d.Limit
	if limit <= 0 {
		limit = defaultHistory
	}
	if limit > maxHistory {
		limit = maxHistory
	}
	msgs, more, err := s.history(d.Conv, d.Before, limit)
	if err != nil {
		return err
	}
	c.enqueue(pack(proto.EvHistory, env.Ref, proto.HistoryData{Conv: d.Conv, Messages: msgs, More: more}))
	return nil
}

func (s *Server) cmdChannels(c *conn, env proto.Envelope) error {
	chans, err := s.convViews(c.user.ID, `c.kind = 'channel' ORDER BY c.name`)
	if err != nil {
		return err
	}
	c.enqueue(pack(proto.EvChannels, env.Ref, proto.ChannelsData{Channels: chans}))
	return nil
}

func (s *Server) cmdCreate(c *conn, env proto.Envelope) error {
	d, err := decode[proto.CreateData](env)
	if err != nil {
		return err
	}
	if d.Kind != proto.KindChannel && d.Kind != proto.KindGroup {
		return errBadRequest("Solo se pueden crear canales o grupos.")
	}
	name := strings.ToLower(strings.TrimSpace(d.Name))
	if !convNameRe.MatchString(name) {
		return errBadRequest("El nombre debe tener de 2 a 32 caracteres: a-z, 0-9, _ o -.")
	}
	members := []int64{c.user.ID}
	if d.Kind == proto.KindGroup {
		if len(d.Members) > maxGroupSeed {
			return errBadRequest("Demasiados miembros iniciales.")
		}
		seen := map[int64]bool{c.user.ID: true}
		for _, id := range d.Members {
			if seen[id] {
				continue
			}
			seen[id] = true
			if _, ok, err := s.userByID(id); err != nil {
				return err
			} else if !ok {
				return errNotFound("Uno de los usuarios no existe.")
			}
			members = append(members, id)
		}
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO convs(kind, name, created) VALUES(?, ?, ?)`, d.Kind, name, nowMillis())
	if err != nil {
		if isUniqueErr(err) {
			return errConflict("Ya existe un canal con ese nombre.")
		}
		return err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return err
	}
	for _, m := range members {
		if err := s.addMember(tx, id, m); err != nil {
			return err
		}
	}
	if d.Kind == proto.KindGroup {
		// The creator is the group's first admin.
		if _, err := tx.Exec(`UPDATE members SET admin = 1 WHERE conv_id = ? AND user_id = ?`, id, c.user.ID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	s.notifyConv(id, c, env.Ref)
	return nil
}

func (s *Server) cmdJoin(c *conn, env proto.Envelope) error {
	d, err := decode[proto.ConvRef](env)
	if err != nil {
		return err
	}
	conv, ok, err := s.convByID(d.Conv)
	if err != nil {
		return err
	}
	// Groups and DMs answer exactly like a missing conversation, so join
	// cannot be used to probe which private IDs exist.
	if !ok || conv.Kind != proto.KindChannel {
		return errNotFound("El canal no existe.")
	}
	member, err := s.isMember(conv.ID, c.user.ID)
	if err != nil {
		return err
	}
	if member {
		view, err := s.convView(conv.ID, c.user.ID)
		if err != nil {
			return err
		}
		c.enqueue(pack(proto.EvConv, env.Ref, view))
		return nil
	}
	if err := s.addMember(s.db, conv.ID, c.user.ID); err != nil {
		return err
	}
	s.notifyConv(conv.ID, c, env.Ref)
	return nil
}

func (s *Server) cmdLeave(c *conn, env proto.Envelope) error {
	d, err := decode[proto.ConvRef](env)
	if err != nil {
		return err
	}
	conv, err := s.requireMember(d.Conv, c.user.ID)
	if err != nil {
		return err
	}
	if conv.Kind == proto.KindDM {
		return errBadRequest("No se puede salir de un mensaje directo.")
	}
	if conv.Kind == proto.KindChannel && conv.Name == proto.GeneralChannel {
		return errForbidden("No se puede salir de #general.")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM members WHERE conv_id = ? AND user_id = ?`, conv.ID, c.user.ID); err != nil {
		return err
	}
	if conv.Kind == proto.KindGroup {
		// If the last admin just left, the longest-standing member takes over.
		if err := ensureGroupAdmin(tx, conv.ID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	gone := proto.ConvRef{Conv: conv.ID}
	plain := pack(proto.EvConvGone, "", gone)
	for oc := range s.conns[c.user.ID] {
		if oc == c && env.Ref != "" {
			oc.enqueue(pack(proto.EvConvGone, env.Ref, gone))
		} else {
			oc.enqueue(plain)
		}
	}
	left, err := s.memberIDs(conv.ID)
	if err != nil {
		return nil // the leave itself succeeded
	}
	if len(left) == 0 && conv.Kind == proto.KindGroup {
		// Nobody can ever get back into an empty group.
		if err := s.deleteConv(conv.ID); err != nil {
			s.log.Printf("error interno: borrando el grupo %d: %v", conv.ID, err)
		}
		return nil
	}
	s.notifyConv(conv.ID, nil, "")
	return nil
}

func (s *Server) cmdDM(c *conn, env proto.Envelope) error {
	d, err := decode[proto.UserRef](env)
	if err != nil {
		return err
	}
	if d.User == c.user.ID {
		return errBadRequest("No puedes abrir un mensaje directo contigo.")
	}
	if _, ok, err := s.userByID(d.User); err != nil {
		return err
	} else if !ok {
		return errNotFound("El usuario no existe.")
	}
	a, b := c.user.ID, d.User
	if a > b {
		a, b = b, a
	}
	var id int64
	err = s.db.QueryRow(`SELECT id FROM convs WHERE kind = 'dm' AND dm_a = ? AND dm_b = ?`, a, b).Scan(&id)
	if err == nil {
		view, err := s.convView(id, c.user.ID)
		if err != nil {
			return err
		}
		c.enqueue(pack(proto.EvConv, env.Ref, view))
		return nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO convs(kind, dm_a, dm_b, created) VALUES('dm', ?, ?, ?)`, a, b, nowMillis())
	if err != nil {
		return err
	}
	if id, err = res.LastInsertId(); err != nil {
		return err
	}
	for _, m := range []int64{a, b} {
		if err := s.addMember(tx, id, m); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// Both sides learn about the new DM, so the peer can show it before
	// the first message arrives.
	s.notifyConv(id, c, env.Ref)
	return nil
}

func (s *Server) cmdInvite(c *conn, env proto.Envelope) error {
	d, err := decode[proto.InviteData](env)
	if err != nil {
		return err
	}
	conv, err := s.requireMember(d.Conv, c.user.ID)
	if err != nil {
		return err
	}
	if conv.Kind != proto.KindGroup {
		return errBadRequest("Solo se puede invitar a grupos.")
	}
	if _, ok, err := s.userByID(d.User); err != nil {
		return err
	} else if !ok {
		return errNotFound("El usuario no existe.")
	}
	already, err := s.isMember(conv.ID, d.User)
	if err != nil {
		return err
	}
	if !already {
		if err := s.addMember(s.db, conv.ID, d.User); err != nil {
			return err
		}
		s.notifyConv(conv.ID, nil, "")
	}
	c.enqueue(pack(proto.EvOK, env.Ref, nil))
	return nil
}

func (s *Server) cmdMembers(c *conn, env proto.Envelope) error {
	d, err := decode[proto.ConvRef](env)
	if err != nil {
		return err
	}
	conv, err := s.requireMember(d.Conv, c.user.ID)
	if err != nil {
		return err
	}
	md, err := s.membersData(conv)
	if err != nil {
		return err
	}
	c.enqueue(pack(proto.EvMembers, env.Ref, md))
	return nil
}

func (s *Server) cmdTyping(c *conn, env proto.Envelope) error {
	d, err := decode[proto.ConvRef](env)
	if err != nil {
		return err
	}
	if _, err := s.requireMember(d.Conv, c.user.ID); err != nil {
		return err
	}
	ids, err := s.memberIDs(d.Conv)
	if err != nil {
		return err
	}
	frame := pack(proto.EvTyping, "", proto.TypingData{Conv: d.Conv, User: c.user.ID})
	for _, id := range ids {
		if id != c.user.ID {
			s.sendUser(id, frame)
		}
	}
	return nil
}

func (s *Server) cmdRead(c *conn, env proto.Envelope) error {
	d, err := decode[proto.ReadData](env)
	if err != nil {
		return err
	}
	if _, err := s.requireMember(d.Conv, c.user.ID); err != nil {
		return err
	}
	// The mark only moves forward and never past the newest message.
	res, err := s.db.Exec(`UPDATE members SET read_mark =
		MIN(?1, COALESCE((SELECT MAX(id) FROM messages WHERE conv_id = ?2), 0))
		WHERE conv_id = ?2 AND user_id = ?3
		  AND read_mark < MIN(?1, COALESCE((SELECT MAX(id) FROM messages WHERE conv_id = ?2), 0))`,
		d.Msg, d.Conv, c.user.ID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil
	}
	var mark int64
	if err := s.db.QueryRow(`SELECT read_mark FROM members WHERE conv_id = ? AND user_id = ?`, d.Conv, c.user.ID).Scan(&mark); err != nil {
		return err
	}
	// Everyone but the connection that read: the other members, and the
	// reader's other sessions.
	ids, err := s.memberIDs(d.Conv)
	if err != nil {
		return err
	}
	read := pack(proto.EvRead, "", proto.ReadEvent{Conv: d.Conv, User: c.user.ID, Msg: mark})
	for _, id := range ids {
		for oc := range s.conns[id] {
			if oc != c {
				oc.enqueue(read)
			}
		}
	}
	if len(s.conns[c.user.ID]) < 2 {
		return nil
	}
	// Keep the user's other sessions in step with the new unread count.
	view, err := s.convView(d.Conv, c.user.ID)
	if err != nil {
		return nil
	}
	frame := pack(proto.EvConv, "", view)
	for oc := range s.conns[c.user.ID] {
		if oc != c {
			oc.enqueue(frame)
		}
	}
	return nil
}

func (s *Server) cmdDelete(c *conn, env proto.Envelope) error {
	d, err := decode[proto.MsgRef](env)
	if err != nil {
		return err
	}
	notFound := errNotFound("El mensaje no existe.")
	var convID, from, fileID int64
	err = s.db.QueryRow(`SELECT conv_id, from_id, COALESCE(file_id, 0) FROM messages WHERE id = ?`, d.Msg).
		Scan(&convID, &from, &fileID)
	if errors.Is(err, sql.ErrNoRows) {
		return notFound
	}
	if err != nil {
		return err
	}
	// Outside the conversation a message is invisible, admin or not.
	member, err := s.isMember(convID, c.user.ID)
	if err != nil {
		return err
	}
	if !member {
		return notFound
	}
	if from != c.user.ID && !c.user.Admin {
		return errForbidden("Solo quien lo escribió o un administrador puede borrar el mensaje.")
	}
	var newest int64
	if err := s.db.QueryRow(`SELECT COALESCE(MAX(id), 0) FROM messages WHERE conv_id = ?`, convID).Scan(&newest); err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`DELETE FROM messages WHERE id = ?`, d.Msg); err != nil {
		return err
	}
	if fileID != 0 {
		if _, err := tx.Exec(`DELETE FROM files WHERE id = ?`, fileID); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if fileID != 0 {
		if err := os.Remove(s.filePath(fileID)); err != nil && !errors.Is(err, os.ErrNotExist) {
			s.log.Printf("no se pudo borrar el archivo %d: %v", fileID, err)
		}
	}
	s.toMembers(convID, proto.EvDeleted, proto.DeletedData{Conv: convID, Msg: d.Msg}, c, env.Ref)
	if newest == d.Msg {
		// The preview changed: give every member the new Last (or none).
		s.notifyConv(convID, nil, "")
	}
	return nil
}

func (s *Server) cmdMkInvite(c *conn, env proto.Envelope) error {
	if err := s.requireServerAdmin(c); err != nil {
		return errForbidden("Solo un administrador puede crear invitaciones.")
	}
	code, err := newInviteCode()
	if err != nil {
		return err
	}
	if _, err := s.db.Exec(`INSERT INTO invites(code_hash, created_by, created) VALUES(?, ?, ?)`,
		hashInvite(code), c.user.ID, nowMillis()); err != nil {
		return err
	}
	c.enqueue(pack(proto.EvInviteCode, env.Ref, proto.InviteCodeData{Code: code}))
	return nil
}
