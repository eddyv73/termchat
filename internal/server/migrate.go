package server

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"strings"
)

// The schema evolves through numbered migrations. PRAGMA user_version holds
// how many have been applied; each one runs in its own transaction together
// with the version bump, so an interrupted upgrade leaves the previous
// version intact and running the upgrade again is harmless.
//
// A migration, once released, is never edited: add a new one instead.

// schemaV1 is the first released schema. Databases created before versioning
// existed have exactly this shape with user_version 0, so applying it to
// them is a no-op (IF NOT EXISTS) that only records the version.
const schemaV1 = `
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

// schemaV2 adds accounts and administration: disabled / must-change flags,
// sessions with an ID, last-seen time and address, and group admins.
// ?1, where used, is the current time in unix milliseconds.
var schemaV2 = []string{
	`ALTER TABLE users ADD COLUMN disabled INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE users ADD COLUMN must_change INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE members ADD COLUMN admin INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE members ADD COLUMN joined INTEGER NOT NULL DEFAULT 0`,
	// Join times were not recorded before; the conversation's creation time
	// is the best lower bound, and ties fall back to the older account.
	`UPDATE members SET joined = (SELECT c.created FROM convs c WHERE c.id = members.conv_id)`,
	`UPDATE members SET admin = 1
	  WHERE conv_id IN (SELECT id FROM convs WHERE kind = 'group')
	    AND user_id = (SELECT MIN(x.user_id) FROM members x WHERE x.conv_id = members.conv_id)`,
	`CREATE TABLE sessions_v2 (
	  id         INTEGER PRIMARY KEY AUTOINCREMENT,
	  token_hash BLOB NOT NULL UNIQUE,
	  user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
	  created    INTEGER NOT NULL,
	  last_seen  INTEGER NOT NULL,
	  addr       TEXT NOT NULL DEFAULT ''
	)`,
	// Existing tokens stay valid; their idle clock starts now.
	`INSERT INTO sessions_v2(token_hash, user_id, created, last_seen)
	  SELECT token_hash, user_id, ?1, ?1 FROM sessions`,
	`DROP TABLE sessions`,
	`ALTER TABLE sessions_v2 RENAME TO sessions`,
	`CREATE INDEX sessions_user ON sessions(user_id)`,
}

// schemaV3 adds replies, edits and per-member mute. reply_to is deliberately
// not a foreign key: the original may be deleted later, and the answer then
// shows it as gone (message IDs are never reused).
var schemaV3 = []string{
	`ALTER TABLE messages ADD COLUMN reply_to INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE messages ADD COLUMN edited INTEGER NOT NULL DEFAULT 0`,
	`ALTER TABLE members ADD COLUMN muted INTEGER NOT NULL DEFAULT 0`,
}

var migrations = []func(tx *sql.Tx, now int64) error{
	func(tx *sql.Tx, now int64) error {
		_, err := tx.Exec(schemaV1)
		return err
	},
	func(tx *sql.Tx, now int64) error {
		for _, q := range schemaV2 {
			var args []any
			if strings.Contains(q, "?1") {
				args = append(args, now)
			}
			if _, err := tx.Exec(q, args...); err != nil {
				return err
			}
		}
		return nil
	},
	func(tx *sql.Tx, now int64) error {
		for _, q := range schemaV3 {
			if _, err := tx.Exec(q); err != nil {
				return err
			}
		}
		return nil
	},
}

// schemaVersion is the version this binary reads and writes.
var schemaVersion = len(migrations)

func dbVersion(q rowQuerier) (int, error) {
	var v int
	err := q.QueryRow(`PRAGMA user_version`).Scan(&v)
	return v, err
}

// migrateDB brings the database at path up to schemaVersion. Before touching
// a database that already holds data it writes a consistent copy next to it
// (termchat.db.v<N>.bak), so a bad upgrade can always be undone by hand.
func migrateDB(db *sql.DB, path string, now int64, logf func(string, ...any)) error {
	v, err := dbVersion(db)
	if err != nil {
		return err
	}
	if v > schemaVersion {
		return fmt.Errorf("la base de datos es de una versión más nueva (esquema %d; este programa conoce hasta %d)", v, schemaVersion)
	}
	if v == schemaVersion {
		return nil
	}
	var hasData int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'users'`).Scan(&hasData); err != nil {
		return err
	}
	if hasData > 0 {
		bak := fmt.Sprintf("%s.v%d.bak", path, v)
		if err := backupDB(db, bak); err != nil {
			return fmt.Errorf("no se pudo respaldar la base de datos antes de actualizarla: %w", err)
		}
		logf("base de datos respaldada en %s antes de actualizar el esquema", bak)
	}
	for {
		done, from, err := migrateStep(db, now)
		if err != nil {
			return fmt.Errorf("actualizando el esquema desde la versión %d: %w", from, err)
		}
		if done {
			return nil
		}
		if hasData > 0 {
			logf("esquema de la base de datos actualizado: versión %d -> %d", from, from+1)
		}
	}
}

// migrateStep applies the next pending migration, if any. The transaction
// takes the write lock up front (see openDB), so two processes starting at
// once cannot apply the same step twice: the second one sees the new version.
func migrateStep(db *sql.DB, now int64) (done bool, from int, err error) {
	tx, err := db.Begin()
	if err != nil {
		return false, 0, err
	}
	defer tx.Rollback()
	if from, err = dbVersion(tx); err != nil {
		return false, from, err
	}
	if from > schemaVersion {
		return false, from, errors.New("otra versión más nueva del programa actualizó la base de datos")
	}
	if from == schemaVersion {
		return true, from, nil
	}
	if err := migrations[from](tx, now); err != nil {
		return false, from, err
	}
	if _, err := tx.Exec(fmt.Sprintf(`PRAGMA user_version = %d`, from+1)); err != nil {
		return false, from, err
	}
	return false, from, tx.Commit()
}

// backupDB writes a consistent snapshot of db to path, replacing a previous
// one, with the same private mode as the database.
func backupDB(db *sql.DB, path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// VACUUM INTO accepts an existing empty file; creating it first fixes its mode.
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	f.Close()
	_, err = db.Exec(`VACUUM INTO ?`, path)
	return err
}
