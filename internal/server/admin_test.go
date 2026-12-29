package server

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/eddyv73/termchat/internal/proto"
)

// The CLI runs against the data directory of a live server, through its own
// database handle, exactly as `docker exec ... /termchat-server admin` does.
func TestAdminCLI(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.SyncInterval = 20 * time.Millisecond })
	x := e.trio()
	ana, beto, caro := x.ana.User.ID, x.beto.User.ID, x.caro.User.ID
	dev := x.wAna.create(proto.KindChannel, "dev")
	x.wBeto.ok(proto.CmdJoin, proto.ConvRef{Conv: dev.ID}, proto.EvConv, nil)
	settleAll([]string{proto.EvPresence, proto.EvUser, proto.EvConv}, x.wAna, x.wBeto, x.wCaro)

	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := runAdmin(e.dir, args, &out, *cheapArgon); err != nil {
			t.Fatalf("admin %v: %v", args, err)
		}
		return out.String()
	}
	runErr := func(want string, args ...string) {
		t.Helper()
		var out bytes.Buffer
		err := runAdmin(e.dir, args, &out, *cheapArgon)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("admin %v: se esperaba un error con %q, llegó %v (salida %q)", args, want, err, out.String())
		}
	}

	// list-users
	out := run("list-users")
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 4 || !strings.HasPrefix(lines[0], "ID") {
		t.Fatalf("list-users:\n%s", out)
	}
	for i, want := range []string{`^1\s+ana\s+sí\s+activa\s+1$`, `^2\s+beto\s+no\s+activa\s+1$`, `^3\s+caro\s+no\s+activa\s+1$`} {
		if !regexp.MustCompile(want).MatchString(lines[i+1]) {
			t.Fatalf("list-users, línea %d: %q no cumple %s", i+1, lines[i+1], want)
		}
	}

	// Usage errors change nothing.
	runErr("falta la orden")
	runErr("orden desconocida", "borrar-todo")
	runErr("argumentos", "set-admin", "beto")
	runErr("argumentos", "disable")
	runErr("argumentos", "list-users", "sobra")
	runErr("on u off", "set-admin", "beto", "quizás")
	runErr("no existe el usuario", "disable", "nadie")
	runErr("no existe el usuario", "reset-password", "nadie")

	// set-admin on: the running server tells everyone and beto can act,
	// with no restart.
	if out := run("set-admin", "Beto", "on"); !strings.Contains(out, "beto ahora es administrador") || !strings.Contains(out, "sin") && !strings.Contains(out, "no hace falta reiniciarlo") {
		t.Fatalf("set-admin on: %q", out)
	}
	for _, w := range []*wsClient{x.wAna, x.wBeto, x.wCaro} {
		if u := w.userEv(beto); !u.Admin || !u.Online || u.Disabled {
			t.Fatalf("EvUser tras set-admin por CLI: %+v", u)
		}
	}
	if c := x.wBeto.convEv(dev.ID); !c.Admin {
		t.Fatalf("beto debía administrar #dev: %+v", c)
	}
	x.wBeto.mkInvite()
	x.wBeto.ok(proto.CmdRename, proto.RenameData{Conv: dev.ID, Name: "dev2"}, proto.EvConv, nil)
	if out := run("set-admin", "beto", "on"); !strings.Contains(out, "ya era administrador") {
		t.Fatalf("set-admin repetido: %q", out)
	}
	x.wCaro.settle()
	x.wCaro.never(proto.EvUser)

	// set-admin off; the last enabled admin is protected.
	run("set-admin", "beto", "off")
	if u := x.wCaro.userEv(beto); u.Admin {
		t.Fatalf("EvUser tras set-admin off: %+v", u)
	}
	x.wBeto.fail(proto.CmdMkInvite, nil, proto.ErrForbidden)
	runErr("al menos un administrador", "set-admin", "ana", "off")
	runErr("al menos un administrador", "disable", "ana")
	if u, _, _ := e.srv.userByID(ana); !u.Admin || u.Disabled {
		t.Fatalf("la protección del último admin falló: %+v", u)
	}
	x.wAna.mkInvite()

	// disable: sockets close, tokens die, login says why.
	if out := run("disable", "caro"); !strings.Contains(out, "deshabilitada") {
		t.Fatalf("disable: %q", out)
	}
	x.wCaro.waitClosed()
	e.wantToken(x.caro.Token, false)
	if u := x.wAna.userEv(caro); !u.Disabled || u.Online {
		t.Fatalf("EvUser tras disable por CLI: %+v", u)
	}
	if _, st, ed := e.login("caro", testPass); st != 403 || ed.Code != proto.ErrDisabled {
		t.Fatalf("login deshabilitado: %d %+v", st, ed)
	}
	if out := run("list-users"); !regexp.MustCompile(`caro\s+no\s+deshabilitada\s+0`).MatchString(out) {
		t.Fatalf("list-users tras disable:\n%s", out)
	}
	if out := run("disable", "caro"); !strings.Contains(out, "ya estaba deshabilitada") {
		t.Fatalf("disable repetido: %q", out)
	}
	// enable
	if out := run("enable", "caro"); !strings.Contains(out, "habilitada") {
		t.Fatalf("enable: %q", out)
	}
	if u := x.wAna.userEv(caro); u.Disabled {
		t.Fatalf("EvUser tras enable por CLI: %+v", u)
	}
	caroAgain := e.mustLogin("caro", testPass)
	wCaro := e.dial(caroAgain.Token)

	// reset-password: prints the temporary password, closes the sessions,
	// and the next login must change it.
	out = run("reset-password", "beto")
	m := regexp.MustCompile(`Contraseña temporal de beto: (\S+)`).FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("reset-password: %q", out)
	}
	x.wBeto.waitClosed()
	e.wantToken(x.beto.Token, false)
	if _, st, _ := e.login("beto", testPass); st != 401 {
		t.Fatalf("la contraseña anterior sigue sirviendo: %d", st)
	}
	tmp := e.mustLogin("beto", m[1])
	if !tmp.MustChangePassword {
		t.Fatal("el login con la temporal debía exigir el cambio")
	}
	if st, code := e.dialFail(tmp.Token); st != 403 || code != proto.ErrForbidden {
		t.Fatalf("ws con cambio pendiente: %d %s", st, code)
	}
	if out := run("list-users"); !regexp.MustCompile(`beto\s+no\s+debe cambiar la contraseña\s+1`).MatchString(out) {
		t.Fatalf("list-users tras reset:\n%s", out)
	}
	var a proto.AuthResp
	if st, ed := e.authPost(tmp.Token, "/api/password", proto.PasswordReq{Old: m[1], New: "otra-clave-larga"}, &a); st != 200 {
		t.Fatalf("cambio tras el reset por CLI: %d %+v", st, ed)
	}
	e.dial(a.Token).stillOpen()

	// revoke-sessions: every socket and token of the user, nobody else's.
	second := e.mustLogin("ana", testPass).Token
	wAna2 := e.dial(second)
	if out := run("revoke-sessions", "ana"); !strings.Contains(out, "Sesiones de ana cerradas: 2") {
		t.Fatalf("revoke-sessions: %q", out)
	}
	x.wAna.waitClosed()
	wAna2.waitClosed()
	e.wantToken(x.ana.Token, false)
	e.wantToken(second, false)
	e.wantToken(caroAgain.Token, true)
	wCaro.stillOpen()
	// The account itself is fine: ana logs in again and is still admin.
	if back := e.mustLogin("ana", testPass); !back.User.Admin || back.MustChangePassword {
		t.Fatalf("ana tras revoke-sessions: %+v", back)
	}
}

// The scenario the CLI exists for: nobody can administer the server any more.
func TestAdminCLIRescue(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.SyncInterval = 20 * time.Millisecond })
	x := e.trio()
	// The only admin forgot the password and has no session left.
	if st, _ := e.authPost(x.ana.Token, "/api/logout", nil, nil); st != 204 {
		t.Fatal("logout")
	}
	x.wBeto.fail(proto.CmdResetPassword, proto.UserRef{User: x.ana.User.ID}, proto.ErrForbidden)

	var out bytes.Buffer
	if err := runAdmin(e.dir, []string{"reset-password", "ana"}, &out, *cheapArgon); err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`Contraseña temporal de ana: (\S+)`).FindStringSubmatch(out.String())
	if m == nil {
		t.Fatalf("salida: %q", out.String())
	}
	tmp := e.mustLogin("ana", m[1])
	var a proto.AuthResp
	if st, ed := e.authPost(tmp.Token, "/api/password", proto.PasswordReq{Old: m[1], New: "clave-recuperada"}, &a); st != 200 {
		t.Fatalf("cambio: %d %+v", st, ed)
	}
	w := e.dial(a.Token)
	if !w.ready.Me.Admin {
		t.Fatal("ana debía seguir siendo admin")
	}
	w.mkInvite()
}

func TestAdminCLIDataDirGuards(t *testing.T) {
	var out bytes.Buffer
	// A wrong directory is reported; no database is created in it.
	dir := t.TempDir()
	err := runAdmin(dir, []string{"list-users"}, &out, *cheapArgon)
	if err == nil || !strings.Contains(err.Error(), "no hay base de datos") {
		t.Fatalf("directorio vacío: %v", err)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Fatalf("el CLI creó archivos en un directorio vacío: %v", entries)
	}
	// A database this binary has not upgraded yet is left alone.
	o := makeOldDB(t)
	err = runAdmin(o.dir, []string{"disable", "beto"}, &out, *cheapArgon)
	if err == nil || !strings.Contains(err.Error(), "esquema") {
		t.Fatalf("base de datos sin migrar: %v", err)
	}
	if _, err := os.Stat(filepath.Join(o.dir, dbFileName+".v0.bak")); err == nil {
		t.Fatal("el CLI migró la base de datos")
	}
	// With the server stopped the CLI still works, and the change is there
	// when the server comes back.
	e := newEnvAt(t, o.dir, nil)
	e.stop()
	out.Reset()
	if err := RunAdmin(o.dir, []string{"set-admin", "caro", "on"}, &out); err != nil {
		t.Fatalf("CLI con el servidor detenido: %v", err)
	}
	if err := runAdmin(o.dir, []string{"revoke-sessions", "beto"}, &out, *cheapArgon); err != nil {
		t.Fatal(err)
	}
	e = newEnvAt(t, o.dir, nil)
	e.wantToken(o.betoToken, false)
	if caro := e.mustLogin("caro", testPass); !caro.User.Admin {
		t.Fatalf("caro debía ser admin tras el reinicio: %+v", caro)
	}
}
