package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	_ "modernc.org/sqlite"

	"github.com/eddyv73/termchat/internal/proto"
)

const canaryPlain = "termchat-master-key-check"

func openDB(path string) (*sql.DB, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	// Create the file ourselves so it is private; SQLite gives the WAL
	// and shm files the same mode as the main file.
	f, err := os.OpenFile(abs, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	f.Close()
	q := url.Values{}
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "foreign_keys(1)")
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "synchronous(NORMAL)")
	q.Add("_pragma", "secure_delete(1)")
	// Every transaction here writes; taking the write lock at BEGIN makes
	// concurrent writers (the server and the admin CLI) queue on
	// busy_timeout instead of failing halfway through.
	q.Set("_txlock", "immediate")
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(abs), RawQuery: q.Encode()}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	if err := db.Ping(); err != nil {
		db.Close()
		return nil, err
	}
	return db, nil
}

func nowMillis() int64 { return time.Now().UnixMilli() }

func (s *Server) nowMillis() int64 { return s.now().UnixMilli() }

// initStore migrates the schema, verifies the master key against the stored
// canary, ensures #general exists and removes leftovers of interrupted uploads.
func (s *Server) initStore() error {
	if err := migrateDB(s.db, s.dbPath, s.nowMillis(), s.log.Printf); err != nil {
		return err
	}
	var canary []byte
	err := s.db.QueryRow(`SELECT v FROM meta WHERE k = 'canary'`).Scan(&canary)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		c, err := s.seal.seal("meta:canary", []byte(canaryPlain))
		if err != nil {
			return err
		}
		if _, err := s.db.Exec(`INSERT INTO meta(k, v) VALUES('canary', ?)`, c); err != nil {
			return err
		}
	case err != nil:
		return err
	default:
		if p, err := s.seal.open("meta:canary", canary); err != nil || string(p) != canaryPlain {
			return errors.New("la llave maestra no corresponde a esta base de datos")
		}
	}
	if _, err := s.db.Exec(`INSERT INTO convs(kind, name, created)
		SELECT 'channel', ?1, ?2 WHERE NOT EXISTS (SELECT 1 FROM convs WHERE kind = 'channel' AND name = ?1)`,
		proto.GeneralChannel, nowMillis()); err != nil {
		return err
	}
	if err := s.purgeExpiredSessions(); err != nil {
		return err
	}
	return s.sweepOrphans()
}

// sweepOrphans removes file rows that never got their message (an upload
// interrupted midway) and blobs on disk without a row.
func (s *Server) sweepOrphans() error {
	if _, err := s.db.Exec(`DELETE FROM files WHERE id NOT IN (SELECT file_id FROM messages WHERE file_id IS NOT NULL)`); err != nil {
		return err
	}
	ids, err := queryIDs(s.db, `SELECT id FROM files`)
	if err != nil {
		return err
	}
	known := make(map[string]bool, len(ids))
	for _, id := range ids {
		known[filepath.Base(s.filePath(id))] = true
	}
	entries, err := os.ReadDir(s.filesDir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if !known[e.Name()] {
			os.Remove(filepath.Join(s.filesDir, e.Name()))
		}
	}
	return nil
}

func (s *Server) filePath(id int64) string {
	return filepath.Join(s.filesDir, strconv.FormatInt(id, 10)+".bin")
}

type execer interface {
	Exec(query string, args ...any) (sql.Result, error)
}

type querier interface {
	Query(query string, args ...any) (*sql.Rows, error)
}

func queryIDs(q querier, query string, args ...any) ([]int64, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// ---- users ----

const userCols = `id, name, admin, disabled`

func (s *Server) userByID(id int64) (proto.User, bool, error) {
	var u proto.User
	err := s.db.QueryRow(`SELECT `+userCols+` FROM users WHERE id = ?`, id).Scan(&u.ID, &u.Name, &u.Admin, &u.Disabled)
	if errors.Is(err, sql.ErrNoRows) {
		return u, false, nil
	}
	return u, err == nil, err
}

// allUsers lists every user; the caller fills in presence.
func (s *Server) allUsers() ([]proto.User, error) {
	return scanUsers(s.db, `SELECT `+userCols+` FROM users ORDER BY name`)
}

// scanUsers runs a query that selects userCols.
func scanUsers(q querier, query string, args ...any) ([]proto.User, error) {
	rows, err := q.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	users := []proto.User{}
	for rows.Next() {
		var u proto.User
		if err := rows.Scan(&u.ID, &u.Name, &u.Admin, &u.Disabled); err != nil {
			return nil, err
		}
		users = append(users, u)
	}
	return users, rows.Err()
}

// ---- conversations ----

type convRow struct {
	ID   int64
	Kind string
	Name string
}

func (s *Server) convByID(id int64) (convRow, bool, error) {
	var c convRow
	err := s.db.QueryRow(`SELECT id, kind, name FROM convs WHERE id = ?`, id).Scan(&c.ID, &c.Kind, &c.Name)
	if errors.Is(err, sql.ErrNoRows) {
		return c, false, nil
	}
	return c, err == nil, err
}

// canManage is the Roles rule of the protocol: groups are managed by their
// own admins, channels by the server admins (and #general by nobody), DMs by
// nobody.
func canManage(conv convRow, groupAdmin, serverAdmin bool) bool {
	switch conv.Kind {
	case proto.KindGroup:
		return groupAdmin
	case proto.KindChannel:
		return serverAdmin && conv.Name != proto.GeneralChannel
	}
	return false
}

func (s *Server) isMember(conv, user int64) (bool, error) {
	var n int
	err := s.db.QueryRow(`SELECT COUNT(*) FROM members WHERE conv_id = ? AND user_id = ?`, conv, user).Scan(&n)
	return n > 0, err
}

func (s *Server) memberIDs(conv int64) ([]int64, error) {
	return queryIDs(s.db, `SELECT user_id FROM members WHERE conv_id = ?`, conv)
}

// addMember joins user to conv. The read mark starts at the newest message
// so history from before joining does not count as unread.
func (s *Server) addMember(q execer, conv, user int64) error {
	_, err := q.Exec(`INSERT OR IGNORE INTO members(conv_id, user_id, read_mark, joined)
		VALUES(?1, ?2, COALESCE((SELECT MAX(id) FROM messages WHERE conv_id = ?1), 0), ?3)`, conv, user, nowMillis())
	return err
}

// convViews returns conversations as seen by user (Joined, Unread, Peer,
// Admin, Muted, Last and, for members, the read marks of everyone else).
// where is a condition over the aliases c (convs) and m (the user's
// membership, NULL when not joined); its parameters start at ?2.
func (s *Server) convViews(user int64, where string, args ...any) ([]proto.Conversation, error) {
	q := `SELECT c.id, c.kind, c.name, COALESCE(c.dm_a, 0), COALESCE(c.dm_b, 0),
		(SELECT COUNT(*) FROM members x WHERE x.conv_id = c.id),
		m.user_id IS NOT NULL,
		CASE WHEN m.user_id IS NULL THEN 0 ELSE
		  (SELECT COUNT(*) FROM messages g WHERE g.conv_id = c.id AND g.id > m.read_mark AND g.from_id <> ?1)
		END,
		lm.id, lm.from_id, lu.name, lm.body, lm.file_id, lm.at, lm.edited, lm.reply_to,
		COALESCE(m.admin, 0), COALESCE((SELECT admin FROM users WHERE id = ?1), 0),
		COALESCE(m.muted, 0)
		FROM convs c LEFT JOIN members m ON m.conv_id = c.id AND m.user_id = ?1
		LEFT JOIN messages lm ON m.user_id IS NOT NULL
		  AND lm.id = (SELECT MAX(id) FROM messages WHERE conv_id = c.id)
		LEFT JOIN users lu ON lu.id = lm.from_id
		WHERE ` + where
	rows, err := s.db.Query(q, append([]any{user}, args...)...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []proto.Conversation{}
	var joined []int64         // conversations that get Reads
	var lasts []*proto.Message // previews that answer another message...
	var lastRefs []int64       // ...and the IDs they answer
	for rows.Next() {
		var c proto.Conversation
		var a, b int64
		var lastID, lastFrom, lastFile, lastAt, lastEdited, lastReply sql.NullInt64
		var lastName sql.NullString
		var lastBody []byte
		var groupAdmin, serverAdmin bool
		if err := rows.Scan(&c.ID, &c.Kind, &c.Name, &a, &b, &c.Members, &c.Joined, &c.Unread,
			&lastID, &lastFrom, &lastName, &lastBody, &lastFile, &lastAt, &lastEdited, &lastReply,
			&groupAdmin, &serverAdmin, &c.Muted); err != nil {
			return nil, err
		}
		c.Admin = canManage(convRow{ID: c.ID, Kind: c.Kind, Name: c.Name}, groupAdmin, serverAdmin)
		// The join only matches for members, so Last never leaks to others.
		if lastID.Valid && c.Joined {
			last := proto.Message{ID: lastID.Int64, Conv: c.ID, From: lastFrom.Int64, FromName: lastName.String,
				At: lastAt.Int64, Edited: lastEdited.Int64}
			if err := s.openBody(&last, lastBody, lastFile.Int64); err != nil {
				// One unreadable row must not lock the user out; the
				// preview is simply missing.
				s.log.Printf("error interno: %v", err)
			} else {
				c.Last = &last
				if lastReply.Int64 != 0 {
					lasts = append(lasts, &last)
					lastRefs = append(lastRefs, lastReply.Int64)
				}
			}
		}
		if c.Kind == proto.KindDM {
			c.Name = ""
			if a == user {
				c.Peer = b
			} else {
				c.Peer = a
			}
		}
		if c.Joined {
			joined = append(joined, c.ID)
		}
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if len(lastRefs) > 0 {
		snaps, err := s.replySnapshots(lastRefs)
		if err != nil {
			return nil, err
		}
		for i, m := range lasts {
			m.Reply = snaps[lastRefs[i]]
		}
	}
	reads, err := s.readMarks(joined, user)
	if err != nil {
		return nil, err
	}
	for i := range out {
		out[i].Reads = reads[out[i].ID]
	}
	return out, nil
}

// readMarks returns, per conversation, the read mark of every member except
// skip (the user the view is built for).
func (s *Server) readMarks(convs []int64, skip int64) (map[int64][]proto.ReadMark, error) {
	out := make(map[int64][]proto.ReadMark, len(convs))
	for len(convs) > 0 {
		n := min(len(convs), sqlChunk)
		ph, args := inList(convs[:n])
		convs = convs[n:]
		rows, err := s.db.Query(`SELECT conv_id, user_id, read_mark FROM members
			WHERE conv_id IN (`+ph+`) AND user_id <> ? ORDER BY conv_id, user_id`, append(args, skip)...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var conv int64
			var rm proto.ReadMark
			if err := rows.Scan(&conv, &rm.User, &rm.Msg); err != nil {
				rows.Close()
				return nil, err
			}
			out[conv] = append(out[conv], rm)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// sqlChunk bounds how many IDs go into one IN (...) list.
const sqlChunk = 500

// inList returns "?,?,..." and the matching arguments for ids.
func inList(ids []int64) (string, []any) {
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return strings.TrimSuffix(strings.Repeat("?,", len(ids)), ","), args
}

func (s *Server) convView(conv, user int64) (proto.Conversation, error) {
	v, err := s.convViews(user, `c.id = ?2`, conv)
	if err != nil {
		return proto.Conversation{}, err
	}
	if len(v) != 1 {
		return proto.Conversation{}, fmt.Errorf("conversación %d no encontrada", conv)
	}
	return v[0], nil
}

// deleteConv removes a conversation with its messages and stored files.
func (s *Server) deleteConv(conv int64) error {
	files, err := queryIDs(s.db, `SELECT id FROM files WHERE conv_id = ?`, conv)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// messages reference files, so they go first.
	for _, q := range []string{
		`DELETE FROM messages WHERE conv_id = ?`,
		`DELETE FROM files WHERE conv_id = ?`,
		`DELETE FROM convs WHERE id = ?`,
	} {
		if _, err := tx.Exec(q, conv); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	for _, id := range files {
		os.Remove(s.filePath(id))
	}
	return nil
}

// ---- messages ----

// msgBody is the sealed part of a message row.
type msgBody struct {
	Text     string `json:"t,omitempty"`
	FileName string `json:"fn,omitempty"`
	FileSize int64  `json:"fs,omitempty"`
}

func msgAD(id int64) string   { return "msg:" + strconv.FormatInt(id, 10) }
func fileAD(id int64) string  { return "file:" + strconv.FormatInt(id, 10) }
func fnameAD(id int64) string { return "fname:" + strconv.FormatInt(id, 10) }

// insertMessage stores a message. The row ID is needed as associated data,
// so the row is created with an empty body and sealed in the same
// transaction. replyTo (0 = none) must already be validated.
func (s *Server) insertMessage(conv int64, from proto.User, text string, file *proto.File, replyTo int64) (proto.Message, error) {
	msg := proto.Message{Conv: conv, From: from.ID, FromName: from.Name, Text: text, File: file, At: nowMillis()}
	body := msgBody{Text: text}
	var fileID any
	if file != nil {
		body.FileName, body.FileSize = file.Name, file.Size
		fileID = file.ID
	}
	tx, err := s.db.Begin()
	if err != nil {
		return msg, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO messages(conv_id, from_id, body, file_id, at, reply_to) VALUES(?, ?, x'', ?, ?, ?)`,
		conv, from.ID, fileID, msg.At, replyTo)
	if err != nil {
		return msg, err
	}
	if msg.ID, err = res.LastInsertId(); err != nil {
		return msg, err
	}
	sealed, err := s.sealBody(msg.ID, body)
	if err != nil {
		return msg, err
	}
	if _, err := tx.Exec(`UPDATE messages SET body = ? WHERE id = ?`, sealed, msg.ID); err != nil {
		return msg, err
	}
	if err := tx.Commit(); err != nil {
		return msg, err
	}
	if replyTo != 0 {
		// The message is stored; a snapshot that cannot be built only costs
		// the quote in this one delivery.
		if err := s.attachReplies([]int64{replyTo}, func(i int, r *proto.Reply) { msg.Reply = r }); err != nil {
			s.log.Printf("error interno: %v", err)
		}
	}
	return msg, nil
}

// sealBody encrypts a message body for the row with the given ID.
func (s *Server) sealBody(id int64, body msgBody) ([]byte, error) {
	plain, err := json.Marshal(body)
	if err != nil {
		return nil, err
	}
	return s.seal.seal(msgAD(id), plain)
}

// openBody decrypts a message row's sealed body into m (m.ID must be set).
func (s *Server) openBody(m *proto.Message, sealed []byte, fileID int64) error {
	plain, err := s.seal.open(msgAD(m.ID), sealed)
	if err != nil {
		return fmt.Errorf("descifrando el mensaje %d: %w", m.ID, err)
	}
	var body msgBody
	if err := json.Unmarshal(plain, &body); err != nil {
		return err
	}
	m.Text = body.Text
	if fileID != 0 {
		m.File = &proto.File{ID: fileID, Name: body.FileName, Size: body.FileSize}
	}
	return nil
}

// msgSelect reads message rows in the shape scanMessage expects.
const msgSelect = `SELECT g.id, g.conv_id, g.from_id, u.name, g.body, COALESCE(g.file_id, 0), g.at, g.edited, g.reply_to
	FROM messages g JOIN users u ON u.id = g.from_id `

type rowScanner interface {
	Scan(dest ...any) error
}

// scanMessage reads one msgSelect row and decrypts it. replyTo is the ID the
// message answers (0 = none); the caller attaches the snapshot.
func (s *Server) scanMessage(row rowScanner) (m proto.Message, replyTo int64, err error) {
	var sealed []byte
	var fileID int64
	if err = row.Scan(&m.ID, &m.Conv, &m.From, &m.FromName, &sealed, &fileID, &m.At, &m.Edited, &replyTo); err != nil {
		return m, 0, err
	}
	return m, replyTo, s.openBody(&m, sealed, fileID)
}

// messageByID loads one message with its Reply snapshot.
func (s *Server) messageByID(id int64) (proto.Message, bool, error) {
	m, replyTo, err := s.scanMessage(s.db.QueryRow(msgSelect+`WHERE g.id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return m, false, nil
	}
	if err != nil {
		return m, false, err
	}
	err = s.attachReplies([]int64{replyTo}, func(i int, r *proto.Reply) { m.Reply = r })
	return m, err == nil, err
}

// replySnippet is the text shown for a quoted message: one line, cut to
// proto.ReplySnippetLen runes.
func replySnippet(text string) string {
	text = strings.Join(strings.Fields(text), " ")
	if utf8.RuneCountInString(text) > proto.ReplySnippetLen {
		text = string([]rune(text)[:proto.ReplySnippetLen])
	}
	return text
}

// replySnapshots builds the Reply for each of the given original message
// IDs as they are now. Originals that no longer exist come back as Gone.
func (s *Server) replySnapshots(ids []int64) (map[int64]*proto.Reply, error) {
	out := make(map[int64]*proto.Reply, len(ids))
	var uniq []int64
	for _, id := range ids {
		if id != 0 && out[id] == nil {
			out[id] = &proto.Reply{ID: id, Gone: true}
			uniq = append(uniq, id)
		}
	}
	for len(uniq) > 0 {
		n := min(len(uniq), sqlChunk)
		ph, args := inList(uniq[:n])
		uniq = uniq[n:]
		rows, err := s.db.Query(`SELECT g.id, g.from_id, u.name, g.body, COALESCE(g.file_id, 0)
			FROM messages g JOIN users u ON u.id = g.from_id WHERE g.id IN (`+ph+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var sealed []byte
			var fileID int64
			m := proto.Message{}
			if err := rows.Scan(&m.ID, &m.From, &m.FromName, &sealed, &fileID); err != nil {
				rows.Close()
				return nil, err
			}
			r := &proto.Reply{ID: m.ID, From: m.From, FromName: m.FromName}
			if err := s.openBody(&m, sealed, fileID); err != nil {
				// The answer is still deliverable; its quote has no text.
				s.log.Printf("error interno: %v", err)
			} else if m.File != nil {
				r.Text, r.File = m.File.Name, true
			} else {
				r.Text = replySnippet(m.Text)
			}
			out[m.ID] = r
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// attachReplies resolves, in one query per sqlChunk originals, the Reply of
// every message whose refs entry (the ID it answers) is not 0 and hands it
// to set with the index of that entry.
func (s *Server) attachReplies(refs []int64, set func(i int, r *proto.Reply)) error {
	if !slices.ContainsFunc(refs, func(id int64) bool { return id != 0 }) {
		return nil
	}
	snaps, err := s.replySnapshots(refs)
	if err != nil {
		return err
	}
	for i := range refs {
		if refs[i] != 0 {
			r := *snaps[refs[i]]
			set(i, &r)
		}
	}
	return nil
}

// history returns up to limit messages older than before (0 = newest),
// oldest first, and whether older ones remain.
func (s *Server) history(conv, before int64, limit int) ([]proto.Message, bool, error) {
	q := msgSelect + `WHERE g.conv_id = ?`
	args := []any{conv}
	if before > 0 {
		q += ` AND g.id < ?`
		args = append(args, before)
	}
	q += ` ORDER BY g.id DESC LIMIT ?`
	args = append(args, limit+1)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	msgs := []proto.Message{}
	var refs []int64
	for rows.Next() {
		m, replyTo, err := s.scanMessage(rows)
		if err != nil {
			return nil, false, err
		}
		msgs = append(msgs, m)
		refs = append(refs, replyTo)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	rows.Close()
	more := len(msgs) > limit
	if more {
		msgs, refs = msgs[:limit], refs[:limit]
	}
	if err := s.attachReplies(refs, func(i int, r *proto.Reply) { msgs[i].Reply = r }); err != nil {
		return nil, false, err
	}
	for i, j := 0, len(msgs)-1; i < j; i, j = i+1, j-1 {
		msgs[i], msgs[j] = msgs[j], msgs[i]
	}
	return msgs, more, nil
}

// isUniqueErr reports whether err is a UNIQUE constraint violation.
func isUniqueErr(err error) bool {
	return err != nil && strings.Contains(err.Error(), "UNIQUE constraint failed")
}
