package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	_ "modernc.org/sqlite"

	"termchat/internal/proto"
)

const schema = `
CREATE TABLE IF NOT EXISTS meta (
  k TEXT PRIMARY KEY,
  v BLOB NOT NULL
);
CREATE TABLE IF NOT EXISTS users (
  id      INTEGER PRIMARY KEY AUTOINCREMENT,
  name    TEXT NOT NULL UNIQUE,
  pass    TEXT NOT NULL,
  admin   INTEGER NOT NULL DEFAULT 0,
  pubkey  TEXT NOT NULL DEFAULT '',
  created INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS sessions (
  token_hash BLOB PRIMARY KEY,
  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  created    INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS invites (
  code_hash  BLOB PRIMARY KEY,
  created_by INTEGER NOT NULL REFERENCES users(id),
  created    INTEGER NOT NULL,
  used_by    INTEGER REFERENCES users(id),
  used_at    INTEGER
);
CREATE TABLE IF NOT EXISTS convs (
  id      INTEGER PRIMARY KEY AUTOINCREMENT,
  kind    TEXT NOT NULL,
  name    TEXT NOT NULL DEFAULT '',
  dm_a    INTEGER REFERENCES users(id),
  dm_b    INTEGER REFERENCES users(id),
  created INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS convs_channel_name ON convs(name) WHERE kind = 'channel';
CREATE UNIQUE INDEX IF NOT EXISTS convs_dm_pair ON convs(dm_a, dm_b) WHERE kind = 'dm';
CREATE TABLE IF NOT EXISTS members (
  conv_id   INTEGER NOT NULL REFERENCES convs(id) ON DELETE CASCADE,
  user_id   INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
  read_mark INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (conv_id, user_id)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS members_user ON members(user_id);
CREATE TABLE IF NOT EXISTS files (
  id       INTEGER PRIMARY KEY AUTOINCREMENT,
  conv_id  INTEGER NOT NULL REFERENCES convs(id) ON DELETE CASCADE,
  uploader INTEGER NOT NULL REFERENCES users(id),
  size     INTEGER NOT NULL,
  name     BLOB NOT NULL, -- sealed, AD "fname:<id>"
  created  INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS messages (
  id      INTEGER PRIMARY KEY AUTOINCREMENT,
  conv_id INTEGER NOT NULL REFERENCES convs(id) ON DELETE CASCADE,
  from_id INTEGER NOT NULL REFERENCES users(id),
  body    BLOB NOT NULL, -- sealed JSON, AD "msg:<id>"
  file_id INTEGER REFERENCES files(id),
  at      INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS messages_conv ON messages(conv_id, id);
CREATE INDEX IF NOT EXISTS messages_file ON messages(file_id) WHERE file_id IS NOT NULL;
`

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

// initStore creates the schema, verifies the master key against the stored
// canary, ensures #general exists and removes leftovers of interrupted uploads.
func (s *Server) initStore() error {
	if _, err := s.db.Exec(schema); err != nil {
		return fmt.Errorf("creando el esquema: %w", err)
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

func (s *Server) userByID(id int64) (proto.User, bool, error) {
	var u proto.User
	err := s.db.QueryRow(`SELECT id, name, admin FROM users WHERE id = ?`, id).Scan(&u.ID, &u.Name, &u.Admin)
	if errors.Is(err, sql.ErrNoRows) {
		return u, false, nil
	}
	return u, err == nil, err
}

func (s *Server) userByToken(token string) (proto.User, bool, error) {
	var u proto.User
	err := s.db.QueryRow(`SELECT u.id, u.name, u.admin FROM sessions s JOIN users u ON u.id = s.user_id
		WHERE s.token_hash = ?`, hashToken(token)).Scan(&u.ID, &u.Name, &u.Admin)
	if errors.Is(err, sql.ErrNoRows) {
		return u, false, nil
	}
	return u, err == nil, err
}

// allUsers lists every user; the caller fills in presence.
func (s *Server) allUsers() ([]proto.User, error) {
	return s.scanUsers(`SELECT id, name, admin FROM users ORDER BY name`)
}

func (s *Server) scanUsers(query string, args ...any) ([]proto.User, error) {
	rows, err := s.db.Query(query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	users := []proto.User{}
	for rows.Next() {
		var u proto.User
		if err := rows.Scan(&u.ID, &u.Name, &u.Admin); err != nil {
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
func (s *Server) addMember(q interface {
	Exec(string, ...any) (sql.Result, error)
}, conv, user int64) error {
	_, err := q.Exec(`INSERT OR IGNORE INTO members(conv_id, user_id, read_mark)
		VALUES(?1, ?2, COALESCE((SELECT MAX(id) FROM messages WHERE conv_id = ?1), 0))`, conv, user)
	return err
}

// convViews returns conversations as seen by user (Joined, Unread, Peer).
// where is a condition over the aliases c (convs) and m (the user's
// membership, NULL when not joined); its parameters start at ?2.
func (s *Server) convViews(user int64, where string, args ...any) ([]proto.Conversation, error) {
	q := `SELECT c.id, c.kind, c.name, COALESCE(c.dm_a, 0), COALESCE(c.dm_b, 0),
		(SELECT COUNT(*) FROM members x WHERE x.conv_id = c.id),
		m.user_id IS NOT NULL,
		CASE WHEN m.user_id IS NULL THEN 0 ELSE
		  (SELECT COUNT(*) FROM messages g WHERE g.conv_id = c.id AND g.id > m.read_mark AND g.from_id <> ?1)
		END,
		lm.id, lm.from_id, lu.name, lm.body, lm.file_id, lm.at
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
	for rows.Next() {
		var c proto.Conversation
		var a, b int64
		var lastID, lastFrom, lastFile, lastAt sql.NullInt64
		var lastName sql.NullString
		var lastBody []byte
		if err := rows.Scan(&c.ID, &c.Kind, &c.Name, &a, &b, &c.Members, &c.Joined, &c.Unread,
			&lastID, &lastFrom, &lastName, &lastBody, &lastFile, &lastAt); err != nil {
			return nil, err
		}
		// The join only matches for members, so Last never leaks to others.
		if lastID.Valid && c.Joined {
			last := proto.Message{ID: lastID.Int64, Conv: c.ID, From: lastFrom.Int64, FromName: lastName.String, At: lastAt.Int64}
			if err := s.openBody(&last, lastBody, lastFile.Int64); err != nil {
				// One unreadable row must not lock the user out; the
				// preview is simply missing.
				s.log.Printf("error interno: %v", err)
			} else {
				c.Last = &last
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
		out = append(out, c)
	}
	return out, rows.Err()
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
// transaction.
func (s *Server) insertMessage(conv int64, from proto.User, text string, file *proto.File) (proto.Message, error) {
	msg := proto.Message{Conv: conv, From: from.ID, FromName: from.Name, Text: text, File: file, At: nowMillis()}
	body := msgBody{Text: text}
	var fileID any
	if file != nil {
		body.FileName, body.FileSize = file.Name, file.Size
		fileID = file.ID
	}
	plain, err := json.Marshal(body)
	if err != nil {
		return msg, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return msg, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO messages(conv_id, from_id, body, file_id, at) VALUES(?, ?, x'', ?, ?)`,
		conv, from.ID, fileID, msg.At)
	if err != nil {
		return msg, err
	}
	if msg.ID, err = res.LastInsertId(); err != nil {
		return msg, err
	}
	sealed, err := s.seal.seal(msgAD(msg.ID), plain)
	if err != nil {
		return msg, err
	}
	if _, err := tx.Exec(`UPDATE messages SET body = ? WHERE id = ?`, sealed, msg.ID); err != nil {
		return msg, err
	}
	return msg, tx.Commit()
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

// history returns up to limit messages older than before (0 = newest),
// oldest first, and whether older ones remain.
func (s *Server) history(conv, before int64, limit int) ([]proto.Message, bool, error) {
	q := `SELECT g.id, g.from_id, u.name, g.body, COALESCE(g.file_id, 0), g.at
		FROM messages g JOIN users u ON u.id = g.from_id WHERE g.conv_id = ?`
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
	for rows.Next() {
		m := proto.Message{Conv: conv}
		var sealed []byte
		var fileID int64
		if err := rows.Scan(&m.ID, &m.From, &m.FromName, &sealed, &fileID, &m.At); err != nil {
			return nil, false, err
		}
		if err := s.openBody(&m, sealed, fileID); err != nil {
			return nil, false, err
		}
		msgs = append(msgs, m)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	more := len(msgs) > limit
	if more {
		msgs = msgs[:limit]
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
