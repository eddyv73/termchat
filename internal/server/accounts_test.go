package server

import (
	"strings"
	"testing"
	"time"

	"github.com/eddyv73/termchat/internal/proto"
)

func TestSessionsListAndRevoke(t *testing.T) {
	e := newEnv(t, nil)
	x := e.trio()
	// ana: the registration session plus two logins.
	t2 := e.mustLogin("ana", testPass).Token
	t3 := e.mustLogin("ana", testPass).Token
	w2, w3 := e.dial(t2), e.dial(t3)
	settleAll([]string{proto.EvPresence, proto.EvUser, proto.EvConv}, x.wAna, x.wBeto, x.wCaro)

	list := x.wAna.sessions()
	if len(list) != 3 {
		t.Fatalf("sesiones: %+v", list)
	}
	// Newest first; only the asking session is Current.
	s3, s2, s1 := list[0], list[1], list[2]
	if !(s3.ID > s2.ID && s2.ID > s1.ID) || !s1.Current || s2.Current || s3.Current {
		t.Fatalf("orden o Current incorrectos: %+v", list)
	}
	for _, s := range list {
		if s.Addr != "127.0.0.1" || s.Created == 0 || s.LastSeen < s.Created {
			t.Fatalf("sesión incompleta: %+v", s)
		}
	}
	if got := w2.sessions(); len(got) != 3 || !got[1].Current {
		t.Fatalf("vista desde la segunda sesión: %+v", got)
	}

	// Only own sessions: beto's ID answers like a missing one.
	betoSes := x.wBeto.sessions()
	x.wAna.fail(proto.CmdRevoke, proto.RevokeData{Session: betoSes[0].ID}, proto.ErrNotFound)
	x.wAna.fail(proto.CmdRevoke, proto.RevokeData{Session: 987654}, proto.ErrNotFound)
	x.wBeto.stillOpen()
	e.wantToken(x.beto.Token, true)

	// Revoking one session: its token dies and its socket is closed.
	var sd proto.SessionsData
	x.wAna.ok(proto.CmdRevoke, proto.RevokeData{Session: s2.ID}, proto.EvSessions, &sd)
	if len(sd.Sessions) != 2 || sd.Sessions[0].ID != s3.ID || sd.Sessions[1].ID != s1.ID {
		t.Fatalf("lista tras revocar: %+v", sd.Sessions)
	}
	w2.waitClosed()
	e.wantToken(t2, false)
	if st, code := e.dialFail(t2); st != 401 || code != proto.ErrAuth {
		t.Fatalf("ws con token revocado: %d %s", st, code)
	}
	e.wantToken(t3, true)
	w3.stillOpen()
	// ana still has two sockets: nobody saw her go offline.
	x.wBeto.never(proto.EvPresence)

	// Session 0: everything but the current one.
	x.wAna.ok(proto.CmdRevoke, proto.RevokeData{Session: 0}, proto.EvSessions, &sd)
	if len(sd.Sessions) != 1 || !sd.Sessions[0].Current || sd.Sessions[0].ID != s1.ID {
		t.Fatalf("lista tras revocar todas: %+v", sd.Sessions)
	}
	w3.waitClosed()
	e.wantToken(t3, false)
	e.wantToken(x.ana.Token, true)
	x.wAna.stillOpen()

	// Revoking the current session: the reply arrives, then the socket closes.
	x.wAna.ok(proto.CmdRevoke, proto.RevokeData{Session: s1.ID}, proto.EvSessions, &sd)
	if len(sd.Sessions) != 0 {
		t.Fatalf("no debía quedar ninguna sesión: %+v", sd.Sessions)
	}
	x.wAna.waitClosed()
	e.wantToken(x.ana.Token, false)
	var p proto.PresenceData
	x.wBeto.expect(proto.EvPresence).Unpack(&p)
	if p.User != x.ana.User.ID || p.Online {
		t.Fatalf("presencia tras cerrar todas las sesiones: %+v", p)
	}
}

func TestLogout(t *testing.T) {
	e := newEnv(t, nil)
	x := e.trio()
	other := e.mustLogin("beto", testPass).Token
	settleAll([]string{proto.EvPresence, proto.EvUser, proto.EvConv}, x.wAna, x.wBeto, x.wCaro)

	if st, ed := e.authPost("", "/api/logout", nil, nil); st != 401 || ed.Code != proto.ErrAuth {
		t.Fatalf("logout sin token: %d %+v", st, ed)
	}
	if st, _ := e.authPost(x.beto.Token, "/api/logout", nil, nil); st != 204 {
		t.Fatalf("logout: %d", st)
	}
	x.wBeto.waitClosed()
	e.wantToken(x.beto.Token, false)
	if st, ed := e.authPost(x.beto.Token, "/api/logout", nil, nil); st != 401 || ed.Code != proto.ErrAuth {
		t.Fatalf("segundo logout: %d %+v", st, ed)
	}
	// Only that token was revoked.
	e.wantToken(other, true)
	var p proto.PresenceData
	x.wAna.expect(proto.EvPresence).Unpack(&p)
	if p.User != x.beto.User.ID || p.Online {
		t.Fatalf("presencia tras logout: %+v", p)
	}
}

func TestSessionExpiry(t *testing.T) {
	clock := newFakeClock()
	e := newEnv(t, func(c *Config) {
		c.Now = clock.Now
		c.SyncInterval = 20 * time.Millisecond
	})
	ana := e.register("ana", nil)
	lastSeen := func() int64 {
		var v int64
		if err := e.srv.db.QueryRow(`SELECT last_seen FROM sessions`).Scan(&v); err != nil {
			t.Fatal(err)
		}
		return v
	}

	// last_seen is written at most once per sessionTouch, not per request.
	start := lastSeen()
	clock.add(time.Minute)
	e.wantToken(ana.Token, true)
	e.wantToken(ana.Token, true)
	if got := lastSeen(); got != start {
		t.Fatalf("last_seen se escribió antes de tiempo: %d -> %d", start, got)
	}
	clock.add(sessionTouch)
	e.wantToken(ana.Token, true)
	if got := lastSeen(); got != clock.Now().UnixMilli() {
		t.Fatalf("last_seen no avanzó: %d", got)
	}

	// The expiry slides: each use buys another SessionIdleDays.
	day := 24 * time.Hour
	for i := 0; i < 3; i++ {
		clock.add((proto.SessionIdleDays - 1) * day)
		e.wantToken(ana.Token, true)
	}
	// Left alone for longer than that, it is gone for every endpoint.
	clock.add((proto.SessionIdleDays + 1) * day)
	e.wantToken(ana.Token, false)
	if st, code := e.dialFail(ana.Token); st != 401 || code != proto.ErrAuth {
		t.Fatalf("ws con sesión caducada: %d %s", st, code)
	}
	if st, ed := e.authPost(ana.Token, "/api/password", proto.PasswordReq{Old: testPass, New: testPass + "2"}, nil); st != 401 || ed.Code != proto.ErrAuth {
		t.Fatalf("password con sesión caducada: %d %+v", st, ed)
	}
	var n int
	e.srv.db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&n)
	if n != 0 {
		t.Fatalf("la sesión caducada sigue guardada")
	}

	// An open socket counts as use: the session outlives any idle period.
	ana = e.mustLogin("ana", testPass)
	w := e.dial(ana.Token)
	for i := 0; i < 3; i++ {
		clock.add((proto.SessionIdleDays - 1) * day)
		want := clock.Now().UnixMilli()
		deadline := time.Now().Add(5 * time.Second)
		for lastSeen() != want {
			if time.Now().After(deadline) {
				t.Fatal("el socket abierto no renovó la sesión")
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	w.stillOpen()
	e.wantToken(ana.Token, true)

	// Sessions that expired while nobody looked are purged at login.
	stale := e.mustLogin("ana", testPass).Token
	w.close()
	clock.add((proto.SessionIdleDays + 1) * day)
	fresh := e.mustLogin("ana", testPass).Token
	e.srv.db.QueryRow(`SELECT COUNT(*) FROM sessions`).Scan(&n)
	if n != 1 {
		t.Fatalf("quedaron %d sesiones; solo debía quedar la nueva", n)
	}
	e.wantToken(stale, false)
	e.wantToken(fresh, true)
}

func TestPasswordChange(t *testing.T) {
	e := newEnv(t, nil)
	x := e.trio()
	t2 := e.mustLogin("beto", testPass).Token
	w2 := e.dial(t2)
	settleAll([]string{proto.EvPresence, proto.EvUser, proto.EvConv}, x.wAna, x.wBeto, x.wCaro)
	const newPass = "otra-clave-larga"
	post := func(token, old, new string) (proto.AuthResp, int, proto.ErrorData) {
		var a proto.AuthResp
		st, ed := e.authPost(token, "/api/password", proto.PasswordReq{Old: old, New: new}, &a)
		return a, st, ed
	}

	if _, st, ed := post("", testPass, newPass); st != 401 || ed.Code != proto.ErrAuth {
		t.Fatalf("sin token: %d %+v", st, ed)
	}
	// A wrong current password is "forbidden": 401 is reserved for a dead token.
	if _, st, ed := post(x.beto.Token, "no-es-esta", newPass); st != 403 || ed.Code != proto.ErrForbidden {
		t.Fatalf("contraseña actual incorrecta: %d %+v", st, ed)
	}
	if _, st, ed := post(x.beto.Token, testPass, "corta"); st != 400 || ed.Code != proto.ErrBadRequest {
		t.Fatalf("contraseña corta: %d %+v", st, ed)
	}
	if _, st, ed := post(x.beto.Token, testPass, testPass); st != 400 || ed.Code != proto.ErrBadRequest {
		t.Fatalf("misma contraseña: %d %+v", st, ed)
	}
	if _, st, ed := post(x.beto.Token, testPass, strings.Repeat("x", maxPasswordBytes+1)); st != 400 || ed.Code != proto.ErrBadRequest {
		t.Fatalf("contraseña enorme: %d %+v", st, ed)
	}
	// Nothing changed so far.
	e.wantToken(x.beto.Token, true)
	e.wantToken(t2, true)

	a, st, ed := post(x.beto.Token, testPass, newPass)
	if st != 200 || a.Token == "" || a.Token == x.beto.Token || a.User.ID != x.beto.User.ID || a.MustChangePassword {
		t.Fatalf("cambio: %d %+v %+v", st, a, ed)
	}
	// The other session is revoked and its socket closed; this session
	// continues under the new token, and its socket stays up.
	w2.waitClosed()
	e.wantToken(t2, false)
	e.wantToken(x.beto.Token, false)
	e.wantToken(a.Token, true)
	x.wBeto.stillOpen()
	x.wAna.never(proto.EvPresence)
	if got := x.wBeto.sessions(); len(got) != 1 || !got[0].Current {
		t.Fatalf("sesiones tras el cambio: %+v", got)
	}
	if _, st, _ := e.login("beto", testPass); st != 401 {
		t.Fatalf("la contraseña vieja sigue sirviendo: %d", st)
	}
	if b := e.mustLogin("beto", newPass); b.MustChangePassword {
		t.Fatal("MustChangePassword sin motivo")
	}
	e.dial(a.Token).stillOpen()
	// Other users are untouched.
	e.wantToken(x.caro.Token, true)
	x.wCaro.stillOpen()
}

func TestPasswordRateLimit(t *testing.T) {
	e := newEnv(t, func(c *Config) { c.AuthPerMinute = 3 })
	ana := e.register("ana", nil) // 1 of the 3 per-IP attempts
	req := proto.PasswordReq{Old: "no-es-esta", New: "otra-clave-larga"}
	for i := 0; i < 2; i++ {
		if st, ed := e.authPost(ana.Token, "/api/password", req, nil); st != 403 {
			t.Fatalf("intento %d: %d %+v", i, st, ed)
		}
	}
	if st, ed := e.authPost(ana.Token, "/api/password", req, nil); st != 429 || ed.Code != proto.ErrRateLimit {
		t.Fatalf("tras el límite: %d %+v", st, ed)
	}
	// Even the right password has to wait.
	req.Old = testPass
	if st, ed := e.authPost(ana.Token, "/api/password", req, nil); st != 429 || ed.Code != proto.ErrRateLimit {
		t.Fatalf("tras el límite, correcta: %d %+v", st, ed)
	}

	// The per-user limit holds even when the per-IP one has room.
	e2 := newEnv(t, func(c *Config) { c.AuthPerMinute = 3 })
	ana = e2.register("ana", nil)
	e2.srv.limiter = newRateLimiter(1000)
	req.Old = "no-es-esta"
	for i := 0; i < 3; i++ {
		if st, _ := e2.authPost(ana.Token, "/api/password", req, nil); st != 403 {
			t.Fatalf("intento %d: %d", i, st)
		}
	}
	if st, ed := e2.authPost(ana.Token, "/api/password", req, nil); st != 429 || ed.Code != proto.ErrRateLimit {
		t.Fatalf("límite por usuario: %d %+v", st, ed)
	}
}

func TestResetPasswordAndMustChange(t *testing.T) {
	e := newEnv(t, nil)
	x := e.trio()
	gen := x.wAna.general()
	other := e.mustLogin("beto", testPass).Token

	x.wBeto.fail(proto.CmdResetPassword, proto.UserRef{User: x.caro.User.ID}, proto.ErrForbidden)
	x.wAna.fail(proto.CmdResetPassword, proto.UserRef{User: x.ana.User.ID}, proto.ErrForbidden)
	x.wAna.fail(proto.CmdResetPassword, proto.UserRef{User: 9999}, proto.ErrNotFound)
	e.wantToken(x.caro.Token, true)

	var tp proto.TempPasswordData
	x.wAna.ok(proto.CmdResetPassword, proto.UserRef{User: x.beto.User.ID}, proto.EvTempPassword, &tp)
	if tp.User != x.beto.User.ID || len(tp.Password) < 16 {
		t.Fatalf("contraseña temporal: %+v", tp)
	}
	// Every session of the target is gone, sockets included.
	x.wBeto.waitClosed()
	e.wantToken(x.beto.Token, false)
	e.wantToken(other, false)
	if _, st, _ := e.login("beto", testPass); st != 401 {
		t.Fatalf("la contraseña anterior sigue sirviendo: %d", st)
	}

	tmp := e.mustLogin("beto", tp.Password)
	if !tmp.MustChangePassword || tmp.Token == "" {
		t.Fatalf("login con la temporal: %+v", tmp)
	}
	// Until the password is changed the account can do nothing else.
	if st, code := e.dialFail(tmp.Token); st != 403 || code != proto.ErrForbidden {
		t.Fatalf("ws con cambio pendiente: %d %s", st, code)
	}
	if resp, body := e.upload(tmp.Token, gen, "x.txt", []byte("x")); resp.StatusCode != 403 || errCode(t, body) != proto.ErrForbidden {
		t.Fatalf("subida con cambio pendiente: %d %s", resp.StatusCode, body)
	}
	if resp, body := e.download(tmp.Token, 1); resp.StatusCode != 403 || errCode(t, body) != proto.ErrForbidden {
		t.Fatalf("descarga con cambio pendiente: %d %s", resp.StatusCode, body)
	}
	// A second login is still pending too.
	if again := e.mustLogin("beto", tp.Password); !again.MustChangePassword {
		t.Fatal("el segundo login perdió MustChangePassword")
	}

	var a proto.AuthResp
	if st, ed := e.authPost(tmp.Token, "/api/password", proto.PasswordReq{Old: "no-es-esta", New: "otra-clave-larga"}, &a); st != 403 || ed.Code != proto.ErrForbidden {
		t.Fatalf("temporal incorrecta: %d %+v", st, ed)
	}
	if st, ed := e.authPost(tmp.Token, "/api/password", proto.PasswordReq{Old: tp.Password, New: "otra-clave-larga"}, &a); st != 200 || a.MustChangePassword {
		t.Fatalf("cambio tras el reset: %d %+v %+v", st, a, ed)
	}
	w := e.dial(a.Token)
	w.sendText(gen, "de vuelta")
	if again := e.mustLogin("beto", "otra-clave-larga"); again.MustChangePassword {
		t.Fatal("MustChangePassword sigue activo tras el cambio")
	}
	if _, st, _ := e.login("beto", tp.Password); st != 401 {
		t.Fatalf("la temporal sigue sirviendo: %d", st)
	}

	// Logout is allowed while the change is pending.
	x.wAna.ok(proto.CmdResetPassword, proto.UserRef{User: x.caro.User.ID}, proto.EvTempPassword, &tp)
	tmp = e.mustLogin("caro", tp.Password)
	if st, _ := e.authPost(tmp.Token, "/api/logout", nil, nil); st != 204 {
		t.Fatalf("logout con cambio pendiente: %d", st)
	}
}

func TestTempPassword(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 200; i++ {
		p, err := newTempPassword()
		if err != nil {
			t.Fatal(err)
		}
		if len(p) != 19 || strings.Count(p, "-") != 3 || seen[p] {
			t.Fatalf("contraseña temporal mal formada o repetida: %q", p)
		}
		if strings.ContainsAny(p, "0O1lIio") {
			t.Fatalf("carácter ambiguo en %q", p)
		}
		if checkNewPassword(p) != nil {
			t.Fatalf("%q no cumple las reglas de contraseña", p)
		}
		seen[p] = true
	}
}

func TestSetAdmin(t *testing.T) {
	e := newEnv(t, nil)
	x := e.trio()
	ana, beto, caro := x.ana.User.ID, x.beto.User.ID, x.caro.User.ID
	gen := x.wAna.general()
	dev := x.wAna.create(proto.KindChannel, "dev")
	x.wBeto.ok(proto.CmdJoin, proto.ConvRef{Conv: dev.ID}, proto.EvConv, nil)
	settleAll([]string{proto.EvPresence, proto.EvUser, proto.EvConv}, x.wAna, x.wBeto, x.wCaro)

	x.wBeto.fail(proto.CmdSetAdmin, proto.SetFlagData{User: caro, On: true}, proto.ErrForbidden)
	x.wBeto.fail(proto.CmdSetAdmin, proto.SetFlagData{User: beto, On: true}, proto.ErrForbidden)
	x.wAna.fail(proto.CmdSetAdmin, proto.SetFlagData{User: ana, On: false}, proto.ErrForbidden)
	x.wAna.fail(proto.CmdSetAdmin, proto.SetFlagData{User: 9999, On: true}, proto.ErrNotFound)
	x.wCaro.never(proto.EvUser)

	x.wAna.ok(proto.CmdSetAdmin, proto.SetFlagData{User: beto, On: true}, proto.EvOK, nil)
	for _, w := range []*wsClient{x.wAna, x.wBeto, x.wCaro} {
		if u := w.userEv(beto); !u.Admin || !u.Online || u.Disabled || u.Name != "beto" {
			t.Fatalf("EvUser tras promover: %+v", u)
		}
	}
	// Server admins manage channels, so beto's view of them changes.
	if c := x.wBeto.convEv(dev.ID); !c.Admin {
		t.Fatalf("beto debía administrar #dev: %+v", c)
	}
	if c := x.wBeto.convEv(gen); c.Admin {
		t.Fatalf("#general no se administra: %+v", c)
	}
	x.wBeto.mkInvite()
	// Repeating it changes nothing and announces nothing.
	x.wAna.ok(proto.CmdSetAdmin, proto.SetFlagData{User: beto, On: true}, proto.EvOK, nil)
	x.wCaro.never(proto.EvUser)
	if w := e.dial(x.beto.Token); !w.ready.Me.Admin {
		t.Fatal("ready.me no refleja el nuevo rol")
	}
	settleAll([]string{proto.EvPresence, proto.EvUser, proto.EvConv}, x.wAna, x.wBeto, x.wCaro)

	// beto, now admin, demotes ana: allowed, an enabled admin remains.
	x.wBeto.ok(proto.CmdSetAdmin, proto.SetFlagData{User: ana, On: false}, proto.EvOK, nil)
	if u := x.wCaro.userEv(ana); u.Admin {
		t.Fatalf("EvUser tras degradar: %+v", u)
	}
	if c := x.wAna.convEv(dev.ID); c.Admin {
		t.Fatalf("ana ya no administra #dev: %+v", c)
	}
	x.wAna.fail(proto.CmdMkInvite, nil, proto.ErrForbidden)
	x.wAna.fail(proto.CmdSetAdmin, proto.SetFlagData{User: caro, On: true}, proto.ErrForbidden)
	x.wAna.fail(proto.CmdSetDisabled, proto.SetFlagData{User: caro, On: true}, proto.ErrForbidden)

	// beto is the last enabled admin: nothing may remove or disable him.
	for name, f := range map[string]func() (bool, error){
		"degradar":      func() (bool, error) { return dbSetAdmin(e.srv.db, beto, false) },
		"deshabilitar":  func() (bool, error) { return dbSetDisabled(e.srv.db, beto, true) },
		"usuario falso": func() (bool, error) { return dbSetAdmin(e.srv.db, 9999, true) },
	} {
		if changed, err := f(); err == nil || changed {
			t.Fatalf("%s: se permitió (%v)", name, changed)
		}
	}
	if _, err := dbSetAdmin(e.srv.db, beto, false); err != errLastAdmin {
		t.Fatalf("error del último admin: %v", err)
	}
	// A disabled admin does not count as a remaining one.
	x.wBeto.ok(proto.CmdSetAdmin, proto.SetFlagData{User: caro, On: true}, proto.EvOK, nil)
	x.wBeto.ok(proto.CmdSetDisabled, proto.SetFlagData{User: caro, On: true}, proto.EvOK, nil)
	if _, err := dbSetAdmin(e.srv.db, beto, false); err != errLastAdmin {
		t.Fatalf("un admin deshabilitado contó como admin: %v", err)
	}
	if _, err := dbSetDisabled(e.srv.db, beto, true); err != errLastAdmin {
		t.Fatalf("un admin deshabilitado contó como admin: %v", err)
	}
	// ...but he can still be demoted while disabled.
	x.wBeto.ok(proto.CmdSetAdmin, proto.SetFlagData{User: caro, On: false}, proto.EvOK, nil)
}

func TestSetDisabled(t *testing.T) {
	e := newEnv(t, nil)
	x := e.trio()
	ana, beto := x.ana.User.ID, x.beto.User.ID
	other := e.mustLogin("beto", testPass).Token
	grp := x.wBeto.create(proto.KindGroup, "equipo", x.caro.User.ID)
	settleAll([]string{proto.EvPresence, proto.EvUser, proto.EvConv}, x.wAna, x.wBeto, x.wCaro)

	x.wBeto.fail(proto.CmdSetDisabled, proto.SetFlagData{User: x.caro.User.ID, On: true}, proto.ErrForbidden)
	x.wAna.fail(proto.CmdSetDisabled, proto.SetFlagData{User: ana, On: true}, proto.ErrForbidden)
	x.wAna.fail(proto.CmdSetDisabled, proto.SetFlagData{User: 9999, On: true}, proto.ErrNotFound)

	x.wAna.ok(proto.CmdSetDisabled, proto.SetFlagData{User: beto, On: true}, proto.EvOK, nil)
	x.wBeto.waitClosed()
	for _, w := range []*wsClient{x.wAna, x.wCaro} {
		if u := w.userEv(beto); !u.Disabled || u.Online || u.Admin {
			t.Fatalf("EvUser tras deshabilitar: %+v", u)
		}
		var p proto.PresenceData
		w.expect(proto.EvPresence).Unpack(&p)
		if p.User != beto || p.Online {
			t.Fatalf("presencia tras deshabilitar: %+v", p)
		}
	}
	e.wantToken(x.beto.Token, false)
	e.wantToken(other, false)
	// The right password learns why; a wrong one learns nothing.
	if _, st, ed := e.login("beto", testPass); st != 403 || ed.Code != proto.ErrDisabled {
		t.Fatalf("login deshabilitado: %d %+v", st, ed)
	}
	if _, st, ed := e.login("beto", "no-es-esta"); st != 401 || ed.Code != proto.ErrAuth {
		t.Fatalf("login deshabilitado con contraseña mala: %d %+v", st, ed)
	}
	// The account stays listed, flagged, and keeps its memberships.
	w := e.dial(x.caro.Token)
	found := false
	for _, u := range w.ready.Users {
		if u.ID == beto {
			found = u.Disabled && !u.Online
		}
	}
	if !found {
		t.Fatalf("beto debía seguir en ready.users como deshabilitado: %+v", w.ready.Users)
	}
	if md := w.members(grp.ID); len(md.Users) != 2 {
		t.Fatalf("miembros del grupo: %+v", md)
	}

	x.wCaro.settle(proto.EvUser, proto.EvPresence)
	x.wAna.ok(proto.CmdSetDisabled, proto.SetFlagData{User: beto, On: false}, proto.EvOK, nil)
	if u := x.wCaro.userEv(beto); u.Disabled {
		t.Fatalf("EvUser tras habilitar: %+v", u)
	}
	e.wantToken(x.beto.Token, false) // old sessions do not come back
	back := e.dial(e.mustLogin("beto", testPass).Token)
	if c, ok := back.conv(grp.ID); !ok || !c.Admin {
		t.Fatalf("beto debía conservar su grupo y su rol: %+v", back.ready.Convs)
	}
}

func TestGroupAdmin(t *testing.T) {
	e := newEnv(t, nil)
	x := e.trio()
	ana, beto, caro := x.ana.User.ID, x.beto.User.ID, x.caro.User.ID
	settleAll([]string{proto.EvPresence, proto.EvUser, proto.EvConv}, x.wAna, x.wBeto, x.wCaro)

	// beto (not a server admin) creates the group: he is its admin.
	grp := x.wBeto.create(proto.KindGroup, "equipo", ana, caro)
	if !grp.Admin {
		t.Fatalf("el creador debía ser admin: %+v", grp)
	}
	for _, w := range []*wsClient{x.wAna, x.wCaro} {
		if c := w.convEv(grp.ID); c.Admin {
			t.Fatalf("solo el creador es admin: %+v", c)
		}
	}
	if md := x.wCaro.members(grp.ID); !sameIDs(md.Admins, beto) || len(md.Users) != 3 {
		t.Fatalf("miembros: %+v", md)
	}
	// A reconnect carries the flag in EvReady.
	if c, ok := e.dial(x.beto.Token).conv(grp.ID); !ok || !c.Admin {
		t.Fatalf("ready sin Admin para el creador: %+v", c)
	}

	// Being a server admin gives no rights inside a group.
	x.wAna.fail(proto.CmdRename, proto.RenameData{Conv: grp.ID, Name: "mio"}, proto.ErrForbidden)
	x.wAna.fail(proto.CmdKick, proto.InviteData{Conv: grp.ID, User: caro}, proto.ErrForbidden)
	x.wCaro.fail(proto.CmdSetGroupAdmin, proto.GroupAdminData{Conv: grp.ID, User: caro, On: true}, proto.ErrForbidden)
	x.wBeto.fail(proto.CmdRename, proto.RenameData{Conv: 9999, Name: "nada"}, proto.ErrNotFound)
	x.wBeto.fail(proto.CmdRename, proto.RenameData{Conv: grp.ID, Name: "Nombre Malo!"}, proto.ErrBadRequest)

	// Rename: every member gets the new name.
	var c proto.Conversation
	x.wBeto.ok(proto.CmdRename, proto.RenameData{Conv: grp.ID, Name: " Equipo-2 "}, proto.EvConv, &c)
	if c.Name != "equipo-2" || !c.Admin {
		t.Fatalf("respuesta de rename: %+v", c)
	}
	for _, w := range []*wsClient{x.wAna, x.wCaro} {
		if c := w.convEv(grp.ID); c.Name != "equipo-2" {
			t.Fatalf("rename no llegó: %+v", c)
		}
	}

	// Promote ana: the sender gets the member list, ana her new view.
	var md proto.MembersData
	x.wBeto.fail(proto.CmdSetGroupAdmin, proto.GroupAdminData{Conv: grp.ID, User: 9999, On: true}, proto.ErrNotFound)
	x.wBeto.ok(proto.CmdSetGroupAdmin, proto.GroupAdminData{Conv: grp.ID, User: ana, On: true}, proto.EvMembers, &md)
	if md.Conv != grp.ID || !sameIDs(md.Admins, ana, beto) || len(md.Users) != 3 {
		t.Fatalf("respuesta de set_group_admin: %+v", md)
	}
	if c := x.wAna.convEv(grp.ID); !c.Admin {
		t.Fatalf("ana debía ser admin: %+v", c)
	}
	x.wCaro.settle()
	x.wCaro.never(proto.EvConv)
	// An admin may step down while another remains; the last one may not.
	x.wBeto.ok(proto.CmdSetGroupAdmin, proto.GroupAdminData{Conv: grp.ID, User: beto, On: false}, proto.EvMembers, &md)
	if !sameIDs(md.Admins, ana) {
		t.Fatalf("admins tras renunciar: %+v", md.Admins)
	}
	if c := x.wBeto.convEv(grp.ID); c.Admin {
		t.Fatalf("beto ya no es admin: %+v", c)
	}
	x.wBeto.fail(proto.CmdSetGroupAdmin, proto.GroupAdminData{Conv: grp.ID, User: beto, On: true}, proto.ErrForbidden)
	x.wAna.fail(proto.CmdSetGroupAdmin, proto.GroupAdminData{Conv: grp.ID, User: ana, On: false}, proto.ErrForbidden)
	if md := x.wAna.members(grp.ID); !sameIDs(md.Admins, ana) {
		t.Fatalf("el grupo se quedó sin admin: %+v", md)
	}

	// Kick. Before it, caro reads history and files.
	secret := x.wAna.sendText(grp.ID, "solo para el equipo")
	resp, body := e.upload(x.ana.Token, grp.ID, "plan.txt", []byte("el plan"))
	if resp.StatusCode != 200 {
		t.Fatalf("subida: %d %s", resp.StatusCode, body)
	}
	var fm proto.Message
	x.wCaro.expect(proto.EvMessage).Unpack(&fm) // the text
	x.wCaro.expect(proto.EvMessage).Unpack(&fm) // the file
	if resp, _ := e.download(x.caro.Token, fm.File.ID); resp.StatusCode != 200 {
		t.Fatalf("caro debía poder descargar antes: %d", resp.StatusCode)
	}
	x.wBeto.fail(proto.CmdKick, proto.InviteData{Conv: grp.ID, User: caro}, proto.ErrForbidden)
	x.wAna.fail(proto.CmdKick, proto.InviteData{Conv: grp.ID, User: ana}, proto.ErrBadRequest)
	x.wAna.fail(proto.CmdKick, proto.InviteData{Conv: grp.ID, User: 9999}, proto.ErrNotFound)
	settleAll([]string{proto.EvConv, proto.EvMessage}, x.wAna, x.wBeto, x.wCaro)

	x.wAna.ok(proto.CmdKick, proto.InviteData{Conv: grp.ID, User: caro}, proto.EvOK, nil)
	var gone proto.ConvRef
	x.wCaro.expect(proto.EvConvGone).Unpack(&gone)
	if gone.Conv != grp.ID {
		t.Fatalf("EvConvGone: %+v", gone)
	}
	for _, w := range []*wsClient{x.wAna, x.wBeto} {
		if c := w.convEv(grp.ID); c.Members != 2 {
			t.Fatalf("los demás debían ver 2 miembros: %+v", c)
		}
	}
	x.wCaro.never(proto.EvConv)
	// Access is gone at once: history, files, sending, and the fan-out.
	x.wCaro.fail(proto.CmdHistory, proto.HistoryReq{Conv: grp.ID}, proto.ErrForbidden)
	x.wCaro.fail(proto.CmdMembers, proto.ConvRef{Conv: grp.ID}, proto.ErrForbidden)
	x.wCaro.fail(proto.CmdSend, proto.SendData{Conv: grp.ID, Text: "sigo aquí"}, proto.ErrForbidden)
	x.wCaro.fail(proto.CmdDelete, proto.MsgRef{Msg: secret.ID}, proto.ErrNotFound)
	if resp, body := e.download(x.caro.Token, fm.File.ID); resp.StatusCode != 403 || errCode(t, body) != proto.ErrForbidden {
		t.Fatalf("descarga tras la expulsión: %d %s", resp.StatusCode, body)
	}
	if resp, body := e.upload(x.caro.Token, grp.ID, "x.txt", []byte("x")); resp.StatusCode != 403 {
		t.Fatalf("subida tras la expulsión: %d %s", resp.StatusCode, body)
	}
	x.wAna.sendText(grp.ID, "ya sin caro")
	x.wBeto.expect(proto.EvMessage)
	x.wCaro.settle()
	x.wCaro.never(proto.EvMessage)
	if _, ok := e.dial(x.caro.Token).conv(grp.ID); ok {
		t.Fatal("el grupo sigue en el ready de la persona expulsada")
	}
	x.wAna.fail(proto.CmdKick, proto.InviteData{Conv: grp.ID, User: caro}, proto.ErrNotFound)

	// When the last admin leaves, the longest-standing member takes over.
	g2 := x.wAna.create(proto.KindGroup, "relevo", caro)
	time.Sleep(5 * time.Millisecond) // join times have millisecond resolution
	x.wAna.ok(proto.CmdInvite, proto.InviteData{Conv: g2.ID, User: beto}, proto.EvOK, nil)
	settleAll([]string{proto.EvConv}, x.wBeto, x.wCaro)
	x.wAna.ok(proto.CmdLeave, proto.ConvRef{Conv: g2.ID}, proto.EvConvGone, nil)
	if c := x.wCaro.convEv(g2.ID); !c.Admin || c.Members != 2 {
		t.Fatalf("caro (la más antigua) debía heredar el grupo: %+v", c)
	}
	if c := x.wBeto.convEv(g2.ID); c.Admin {
		t.Fatalf("beto llegó después; no hereda: %+v", c)
	}
	if md := x.wBeto.members(g2.ID); !sameIDs(md.Admins, caro) {
		t.Fatalf("admins tras el relevo: %+v", md)
	}
	// A non-admin leaving changes nothing.
	x.wBeto.ok(proto.CmdLeave, proto.ConvRef{Conv: g2.ID}, proto.EvConvGone, nil)
	if md := x.wCaro.members(g2.ID); !sameIDs(md.Admins, caro) || len(md.Users) != 1 {
		t.Fatalf("admins tras salir beto: %+v", md)
	}
}

func TestChannelAndDMAdmin(t *testing.T) {
	e := newEnv(t, nil)
	x := e.trio()
	ana, beto, caro := x.ana.User.ID, x.beto.User.ID, x.caro.User.ID
	gen := x.wAna.general()

	// A channel belongs to the server admins, not to whoever created it.
	dev := x.wBeto.create(proto.KindChannel, "dev")
	if dev.Admin {
		t.Fatalf("crear un canal no da su administración: %+v", dev)
	}
	x.wCaro.ok(proto.CmdJoin, proto.ConvRef{Conv: dev.ID}, proto.EvConv, nil)
	settleAll([]string{proto.EvPresence, proto.EvUser, proto.EvConv}, x.wAna, x.wBeto, x.wCaro)
	x.wBeto.fail(proto.CmdRename, proto.RenameData{Conv: dev.ID, Name: "mio"}, proto.ErrForbidden)
	x.wBeto.fail(proto.CmdKick, proto.InviteData{Conv: dev.ID, User: caro}, proto.ErrForbidden)
	x.wBeto.fail(proto.CmdSetGroupAdmin, proto.GroupAdminData{Conv: dev.ID, User: beto, On: true}, proto.ErrForbidden)
	x.wAna.fail(proto.CmdSetGroupAdmin, proto.GroupAdminData{Conv: dev.ID, User: beto, On: true}, proto.ErrBadRequest)

	// The channel list tells each user what they may manage.
	admins := func(w *wsClient) map[string]bool {
		var cd proto.ChannelsData
		w.ok(proto.CmdChannels, nil, proto.EvChannels, &cd)
		m := map[string]bool{}
		for _, c := range cd.Channels {
			m[c.Name] = c.Admin
		}
		return m
	}
	if m := admins(x.wAna); !m["dev"] || m[proto.GeneralChannel] {
		t.Fatalf("canales de la admin: %+v", m)
	}
	if m := admins(x.wBeto); m["dev"] || m[proto.GeneralChannel] {
		t.Fatalf("canales de beto: %+v", m)
	}
	if c, _ := x.wAna.conv(gen); c.Admin {
		t.Fatalf("#general no se administra: %+v", c)
	}
	if md := x.wAna.members(gen); len(md.Admins) != 0 {
		t.Fatalf("#general no tiene admins: %+v", md.Admins)
	}

	// A server admin renames a channel without being in it.
	var c proto.Conversation
	x.wAna.fail(proto.CmdRename, proto.RenameData{Conv: dev.ID, Name: proto.GeneralChannel}, proto.ErrConflict)
	x.wAna.ok(proto.CmdRename, proto.RenameData{Conv: dev.ID, Name: "desarrollo"}, proto.EvConv, &c)
	if c.Name != "desarrollo" || c.Joined || !c.Admin {
		t.Fatalf("respuesta de rename a la admin: %+v", c)
	}
	for _, w := range []*wsClient{x.wBeto, x.wCaro} {
		if c := w.convEv(dev.ID); c.Name != "desarrollo" || c.Admin {
			t.Fatalf("rename no llegó a los miembros: %+v", c)
		}
	}
	// ...and kicks from it; once a member, she is listed as its admin.
	x.wAna.ok(proto.CmdKick, proto.InviteData{Conv: dev.ID, User: caro}, proto.EvOK, nil)
	x.wCaro.expect(proto.EvConvGone)
	if c := x.wBeto.convEv(dev.ID); c.Members != 1 {
		t.Fatalf("miembros tras expulsar: %+v", c)
	}
	x.wCaro.fail(proto.CmdHistory, proto.HistoryReq{Conv: dev.ID}, proto.ErrForbidden)
	x.wAna.ok(proto.CmdJoin, proto.ConvRef{Conv: dev.ID}, proto.EvConv, &c)
	if !c.Admin || !c.Joined {
		t.Fatalf("vista de la admin al unirse: %+v", c)
	}
	if md := x.wBeto.members(dev.ID); !sameIDs(md.Admins, ana) {
		t.Fatalf("admins del canal: %+v", md)
	}

	// #general is fixed.
	x.wAna.fail(proto.CmdRename, proto.RenameData{Conv: gen, Name: "otro"}, proto.ErrForbidden)
	x.wAna.fail(proto.CmdKick, proto.InviteData{Conv: gen, User: beto}, proto.ErrForbidden)
	x.wBeto.fail(proto.CmdKick, proto.InviteData{Conv: gen, User: caro}, proto.ErrForbidden)
	if md := x.wAna.members(gen); len(md.Users) != 3 {
		t.Fatalf("alguien salió de #general: %+v", md)
	}

	// DMs have no admins: members get bad_request, outsiders forbidden.
	var dm proto.Conversation
	x.wBeto.ok(proto.CmdDM, proto.UserRef{User: caro}, proto.EvConv, &dm)
	if dm.Admin {
		t.Fatalf("un DM no tiene admin: %+v", dm)
	}
	x.wBeto.fail(proto.CmdRename, proto.RenameData{Conv: dm.ID, Name: "nuestro"}, proto.ErrBadRequest)
	x.wBeto.fail(proto.CmdKick, proto.InviteData{Conv: dm.ID, User: caro}, proto.ErrBadRequest)
	x.wBeto.fail(proto.CmdSetGroupAdmin, proto.GroupAdminData{Conv: dm.ID, User: beto, On: true}, proto.ErrBadRequest)
	x.wAna.fail(proto.CmdRename, proto.RenameData{Conv: dm.ID, Name: "ajeno"}, proto.ErrForbidden)
	x.wAna.fail(proto.CmdKick, proto.InviteData{Conv: dm.ID, User: caro}, proto.ErrForbidden)
	if md := x.wBeto.members(dm.ID); len(md.Admins) != 0 || len(md.Users) != 2 {
		t.Fatalf("miembros del DM: %+v", md)
	}
}
