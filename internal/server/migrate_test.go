package server

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/eddyv73/termchat/internal/proto"
)

// oldSchema is the schema of the databases in production before schema
// versioning existed, copied verbatim from that release. It is a fixture:
// it must never be edited to follow later schema changes.
const oldSchema = `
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

type oldDB struct {
	dir                       string
	ana, beto, caro           int64
	general, group, dm, empty int64
	anaToken, betoToken       string
	fileID                    int64
	fileData                  []byte
}

// makeOldDB builds a data directory the way the previous release left it,
// writing every row with raw SQL in the old shape.
func makeOldDB(t *testing.T) *oldDB {
	t.Helper()
	o := &oldDB{dir: t.TempDir(), fileData: []byte("contenido del archivo viejo")}
	if err := os.MkdirAll(filepath.Join(o.dir, "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", "file:"+filepath.Join(o.dir, dbFileName)+"?_pragma=journal_mode(WAL)&_pragma=foreign_keys(1)")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	seal, err := newSealer(testKey())
	if err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) int64 {
		t.Helper()
		res, err := db.Exec(q, args...)
		if err != nil {
			t.Fatalf("%s: %v", q, err)
		}
		id, _ := res.LastInsertId()
		return id
	}
	sealed := func(ad string, plain []byte) []byte {
		t.Helper()
		b, err := seal.seal(ad, plain)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	exec(oldSchema)
	exec(`INSERT INTO meta(k, v) VALUES('canary', ?)`, sealed("meta:canary", []byte(canaryPlain)))
	old := time.Now().Add(-90 * 24 * time.Hour).UnixMilli()
	user := func(name string, admin bool) int64 {
		hash, err := hashPassword(*cheapArgon, testPass)
		if err != nil {
			t.Fatal(err)
		}
		return exec(`INSERT INTO users(name, pass, admin, pubkey, created) VALUES(?, ?, ?, 'pk-'||?, ?)`, name, hash, admin, name, old)
	}
	o.ana, o.beto, o.caro = user("ana", true), user("beto", false), user("caro", false)
	o.general = exec(`INSERT INTO convs(kind, name, created) VALUES('channel', 'general', ?)`, old)
	o.group = exec(`INSERT INTO convs(kind, name, created) VALUES('group', 'equipo', ?)`, old+1000)
	o.dm = exec(`INSERT INTO convs(kind, dm_a, dm_b, created) VALUES('dm', ?, ?, ?)`, o.ana, o.beto, old+2000)
	o.empty = exec(`INSERT INTO convs(kind, name, created) VALUES('group', 'vacio', ?)`, old+3000)
	member := func(conv int64, users ...int64) {
		for _, u := range users {
			exec(`INSERT INTO members(conv_id, user_id, read_mark) VALUES(?, ?, 0)`, conv, u)
		}
	}
	member(o.general, o.ana, o.beto, o.caro)
	// Inserted newest account first: the migration must not depend on row order.
	member(o.group, o.caro, o.beto)
	member(o.dm, o.ana, o.beto)
	member(o.empty, o.caro)
	msg := func(conv, from int64, text string, file *proto.File) int64 {
		body := msgBody{Text: text}
		var fileID any
		if file != nil {
			body.FileName, body.FileSize, fileID = file.Name, file.Size, file.ID
		}
		plain, _ := json.Marshal(body)
		id := exec(`INSERT INTO messages(conv_id, from_id, body, file_id, at) VALUES(?, ?, x'', ?, ?)`, conv, from, fileID, old+5000)
		exec(`UPDATE messages SET body = ? WHERE id = ?`, sealed(msgAD(id), plain), id)
		return id
	}
	msg(o.general, o.ana, "hola a todos", nil)
	msg(o.general, o.beto, "hola ana", nil)
	msg(o.group, o.caro, "secreto del equipo", nil)
	msg(o.dm, o.beto, "solo para ana", nil)
	o.fileID = exec(`INSERT INTO files(conv_id, uploader, size, name, created) VALUES(?, ?, ?, x'', ?)`, o.group, o.beto, len(o.fileData), old)
	exec(`UPDATE files SET name = ? WHERE id = ?`, sealed(fnameAD(o.fileID), []byte("viejo.txt")), o.fileID)
	if err := os.WriteFile(filepath.Join(o.dir, "files", "1.bin"), sealed(fileAD(o.fileID), o.fileData), 0o600); err != nil {
		t.Fatal(err)
	}
	msg(o.group, o.beto, "", &proto.File{ID: o.fileID, Name: "viejo.txt", Size: int64(len(o.fileData))})
	token := func(u int64) string {
		tok, hash, err := newToken()
		if err != nil {
			t.Fatal(err)
		}
		exec(`INSERT INTO sessions(token_hash, user_id, created) VALUES(?, ?, ?)`, hash, u, old)
		return tok
	}
	o.anaToken, o.betoToken = token(o.ana), token(o.beto)
	exec(`INSERT INTO invites(code_hash, created_by, created) VALUES(?, ?, ?)`, hashInvite("AAAA-BBBB-CCCC-DDDD"), o.ana, old)
	exec(`INSERT INTO invites(code_hash, created_by, created, used_by, used_at) VALUES(?, ?, ?, ?, ?)`, hashInvite("EEEE-FFFF-GGGG-HHHH"), o.ana, old, o.beto, old)
	return o
}

func tableCounts(t *testing.T, db *sql.DB) map[string]int {
	t.Helper()
	out := map[string]int{}
	for _, tbl := range []string{"meta", "users", "sessions", "invites", "convs", "members", "files", "messages"} {
		var n int
		if err := db.QueryRow(`SELECT COUNT(*) FROM ` + tbl).Scan(&n); err != nil {
			t.Fatalf("contando %s: %v", tbl, err)
		}
		out[tbl] = n
	}
	return out
}

func TestMigrateOldDatabase(t *testing.T) {
	o := makeOldDB(t)
	var logs bytes.Buffer
	open := func() *env {
		return newEnvAt(t, o.dir, func(c *Config) { c.Logger = logTo(&logs) })
	}
	raw, err := sql.Open("sqlite", "file:"+filepath.Join(o.dir, dbFileName))
	if err != nil {
		t.Fatal(err)
	}
	before := tableCounts(t, raw)
	raw.Close()
	startedAt := time.Now().UnixMilli()

	e := open()
	if v, err := dbVersion(e.srv.db); err != nil || v != schemaVersion || schemaVersion < 2 {
		t.Fatalf("versión del esquema tras migrar: %d (%v)", v, err)
	}
	if after := tableCounts(t, e.srv.db); len(after) != len(before) {
		t.Fatal("faltan tablas")
	} else {
		for tbl, n := range before {
			if after[tbl] != n {
				t.Fatalf("la tabla %s pasó de %d a %d filas", tbl, n, after[tbl])
			}
		}
	}
	// A consistent copy of the old database was kept, in the old shape.
	bak := filepath.Join(o.dir, dbFileName+".v0.bak")
	if fi, err := os.Stat(bak); err != nil || fi.Size() == 0 || fi.Mode().Perm() != 0o600 {
		t.Fatalf("respaldo previo a la migración: %v %v", fi, err)
	}
	bdb, err := sql.Open("sqlite", "file:"+bak)
	if err != nil {
		t.Fatal(err)
	}
	if got := tableCounts(t, bdb); got["messages"] != before["messages"] || got["users"] != 3 {
		t.Fatalf("el respaldo no tiene los datos: %+v", got)
	}
	if _, err := bdb.Exec(`SELECT disabled FROM users`); err == nil {
		t.Fatal("el respaldo debía conservar el esquema viejo")
	}
	bdb.Close()
	if !strings.Contains(logs.String(), "respaldada") || !strings.Contains(logs.String(), "versión 1 -> 2") {
		t.Fatalf("la migración no quedó en el log: %q", logs.String())
	}

	// Old tokens keep working; their clocks start at the migration.
	wAna, wBeto := e.dial(o.anaToken), e.dial(o.betoToken)
	if me := wAna.ready.Me; me.ID != o.ana || !me.Admin || me.Disabled || me.Name != "ana" {
		t.Fatalf("ready.me de ana: %+v", me)
	}
	if len(wAna.ready.Users) != 3 || len(wAna.ready.Convs) != 2 || len(wBeto.ready.Convs) != 3 {
		t.Fatalf("ready tras migrar: %d usuarios, %d y %d conversaciones", len(wAna.ready.Users), len(wAna.ready.Convs), len(wBeto.ready.Convs))
	}
	for _, u := range wAna.ready.Users {
		if u.Disabled {
			t.Fatalf("nadie debía quedar deshabilitado: %+v", u)
		}
	}
	ses := wAna.sessions()
	if len(ses) != 1 || !ses[0].Current || ses[0].ID == 0 || ses[0].Created < startedAt || ses[0].LastSeen < startedAt {
		t.Fatalf("sesión migrada: %+v (migración en %d)", ses, startedAt)
	}

	// History is readable and decrypts with the same master key.
	h := wAna.history(o.general, 0, 0)
	if len(h.Messages) != 2 || h.Messages[0].Text != "hola a todos" || h.Messages[1].Text != "hola ana" || h.Messages[1].FromName != "beto" {
		t.Fatalf("historial de #general: %+v", h.Messages)
	}
	if h := wAna.history(o.dm, 0, 0); len(h.Messages) != 1 || h.Messages[0].Text != "solo para ana" {
		t.Fatalf("historial del DM: %+v", h.Messages)
	}
	h = wBeto.history(o.group, 0, 0)
	if len(h.Messages) != 2 || h.Messages[0].Text != "secreto del equipo" || h.Messages[1].File == nil || h.Messages[1].File.Name != "viejo.txt" {
		t.Fatalf("historial del grupo: %+v", h.Messages)
	}
	if resp, body := e.download(o.betoToken, o.fileID); resp.StatusCode != 200 || !bytes.Equal(body, o.fileData) {
		t.Fatalf("archivo viejo: %d %q", resp.StatusCode, body)
	}
	if c, _ := wBeto.conv(o.group); c.Last == nil || c.Last.File == nil || c.Members != 2 {
		t.Fatalf("vista del grupo: %+v", c)
	}
	wAna.fail(proto.CmdHistory, proto.HistoryReq{Conv: o.group}, proto.ErrForbidden)

	// Passwords still verify; a new login is an ordinary session.
	caro := e.mustLogin("caro", testPass)
	if caro.MustChangePassword || caro.User.ID != o.caro {
		t.Fatalf("login de caro: %+v", caro)
	}
	wCaro := e.dial(caro.Token)

	// Every existing group got an admin: its longest-standing member, which
	// for data without join times is the oldest account in it.
	if c, _ := wBeto.conv(o.group); !c.Admin {
		t.Fatalf("beto debía administrar el grupo: %+v", c)
	}
	if c, _ := wCaro.conv(o.group); c.Admin {
		t.Fatalf("caro no debía administrar el grupo: %+v", c)
	}
	if md := wCaro.members(o.group); !sameIDs(md.Admins, o.beto) {
		t.Fatalf("admins del grupo migrado: %+v", md)
	}
	if md := wCaro.members(o.empty); !sameIDs(md.Admins, o.caro) {
		t.Fatalf("admins del grupo de una sola persona: %+v", md)
	}
	if md := wAna.members(o.dm); len(md.Admins) != 0 {
		t.Fatalf("un DM no tiene admins: %+v", md)
	}
	var n int
	e.srv.db.QueryRow(`SELECT COUNT(*) FROM members m JOIN convs c ON c.id = m.conv_id WHERE m.admin = 1 AND c.kind <> 'group'`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d admins fuera de grupos", n)
	}
	e.srv.db.QueryRow(`SELECT COUNT(*) FROM members m JOIN convs c ON c.id = m.conv_id WHERE m.joined <> c.created`).Scan(&n)
	if n != 0 {
		t.Fatalf("%d miembros sin fecha de ingreso", n)
	}

	// The upgraded database takes the new features and new data.
	var c proto.Conversation
	wBeto.ok(proto.CmdRename, proto.RenameData{Conv: o.group, Name: "equipo-nuevo"}, proto.EvConv, &c)
	wBeto.ok(proto.CmdKick, proto.InviteData{Conv: o.group, User: o.caro}, proto.EvOK, nil)
	wBeto.sendText(o.group, "mensaje nuevo")
	wAna.ok(proto.CmdSetDisabled, proto.SetFlagData{User: o.caro, On: true}, proto.EvOK, nil)
	wCaro.waitClosed()
	// The unused invite from before still registers a user.
	if a, st, ed := e.tryRegister("dani", "aaaa-bbbb-cccc-dddd"); st != 200 || a.User.Admin {
		t.Fatalf("registro con la invitación vieja: %d %+v", st, ed)
	}
	if _, st, ed := e.tryRegister("eli", "EEEE-FFFF-GGGG-HHHH"); st != 403 || ed.Code != proto.ErrInvite {
		t.Fatalf("la invitación usada volvió a servir: %d %+v", st, ed)
	}
	counts := tableCounts(t, e.srv.db)

	// Restarting is a no-op: same version, same data, no second backup.
	wAna.close()
	wBeto.close()
	e.stop()
	if err := os.Remove(bak); err != nil {
		t.Fatal(err)
	}
	logs.Reset()
	e = open()
	if v, _ := dbVersion(e.srv.db); v != schemaVersion {
		t.Fatalf("versión tras reiniciar: %d", v)
	}
	if _, err := os.Stat(bak); err == nil {
		t.Fatal("se respaldó de nuevo una base de datos ya migrada")
	}
	if strings.Contains(logs.String(), "esquema") {
		t.Fatalf("la migración corrió dos veces: %q", logs.String())
	}
	if again := tableCounts(t, e.srv.db); !sameCounts(again, counts) {
		t.Fatalf("el reinicio cambió los datos: %+v -> %+v", counts, again)
	}
	wBeto = e.dial(o.betoToken)
	if h := wBeto.history(o.group, 0, 0); len(h.Messages) != 3 || h.Messages[2].Text != "mensaje nuevo" {
		t.Fatalf("historial tras reiniciar: %+v", h.Messages)
	}
	if c, _ := wBeto.conv(o.group); c.Name != "equipo-nuevo" || !c.Admin || c.Members != 1 {
		t.Fatalf("grupo tras reiniciar: %+v", c)
	}
	if _, st, ed := e.login("caro", testPass); st != 403 || ed.Code != proto.ErrDisabled {
		t.Fatalf("caro debía seguir deshabilitada: %d %+v", st, ed)
	}
}

func sameCounts(a, b map[string]int) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestMigrateFreshAndGuards(t *testing.T) {
	// A new database is created at the current version, with no backup.
	e := newEnv(t, nil)
	if v, _ := dbVersion(e.srv.db); v != schemaVersion {
		t.Fatalf("versión de una base nueva: %d", v)
	}
	if m, _ := filepath.Glob(filepath.Join(e.dir, "*.bak")); len(m) != 0 {
		t.Fatalf("respaldo innecesario: %v", m)
	}
	// Fresh and migrated databases have the same tables and columns.
	o := makeOldDB(t)
	m := newEnvAt(t, o.dir, nil)
	shape := func(db *sql.DB) string {
		rows, err := db.Query(`SELECT m.name, p.name, p.type, p."notnull", p.pk FROM sqlite_master m
			JOIN pragma_table_info(m.name) p WHERE m.type = 'table' AND m.name NOT LIKE 'sqlite_%' ORDER BY m.name, p.name`)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var b strings.Builder
		for rows.Next() {
			var tbl, col, typ string
			var notnull, pk int
			if err := rows.Scan(&tbl, &col, &typ, &notnull, &pk); err != nil {
				t.Fatal(err)
			}
			b.WriteString(strings.Join([]string{tbl, col, typ}, ".") + " " + string(rune('0'+notnull)) + string(rune('0'+pk)) + "\n")
		}
		return b.String()
	}
	if a, b := shape(e.srv.db), shape(m.srv.db); a != b || !strings.Contains(a, "sessions.last_seen") {
		t.Fatalf("esquemas distintos:\n-- nueva --\n%s-- migrada --\n%s", a, b)
	}

	// A step that fails leaves the database exactly as it was.
	o2 := makeOldDB(t)
	path := filepath.Join(o2.dir, dbFileName)
	db, err := openDB(path)
	if err != nil {
		t.Fatal(err)
	}
	// Sabotage: a table the next migration wants to create already exists.
	if _, err := db.Exec(`CREATE TABLE sessions_v2 (x)`); err != nil {
		t.Fatal(err)
	}
	if err := migrateDB(db, path, 1, t.Logf); err == nil {
		t.Fatal("la migración saboteada no falló")
	}
	if v, _ := dbVersion(db); v != 1 {
		t.Fatalf("una migración fallida debía quedar en la versión 1, no %d", v)
	}
	if _, err := db.Exec(`SELECT disabled FROM users`); err == nil {
		t.Fatal("la migración fallida dejó cambios a medias")
	}
	if _, err := db.Exec(`DROP TABLE sessions_v2`); err != nil {
		t.Fatal(err)
	}
	if err := migrateDB(db, path, 1, t.Logf); err != nil {
		t.Fatalf("reintento de la migración: %v", err)
	}
	if n := tableCounts(t, db); n["sessions"] != 2 || n["messages"] != 5 {
		t.Fatalf("datos tras el reintento: %+v", n)
	}

	// A database written by a newer release is refused, untouched.
	if _, err := db.Exec(`PRAGMA user_version = 99`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	_, err = New(Config{DataDir: o2.dir, MasterKey: testKey(), Argon: cheapArgon})
	if err == nil || !regexp.MustCompile(`más nueva`).MatchString(err.Error()) {
		t.Fatalf("se abrió una base de datos de una versión futura: %v", err)
	}
}
