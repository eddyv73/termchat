package client

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/eddyv73/termchat/internal/proto"
)

const testToken = "tok-123"

// fakeServer speaks just enough of the proto contract for the client tests.
type fakeServer struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	nextID   int64
	files    map[int64][]byte
	names    map[int64]string
	lastReg  proto.RegisterReq
	conns    []*websocket.Conn
	accepted int
	token    string   // the one valid token
	password string   // the one valid password
	revoked  []string // tokens passed to POST /api/logout
	cmds     []string // administration commands received, as "type payload"
}

func newFakeServer(t *testing.T, tlsCfg *tls.Config, ln net.Listener) *fakeServer {
	t.Helper()
	f := &fakeServer{t: t, files: map[int64][]byte{}, names: map[int64]string{}, nextID: 100,
		token: testToken, password: "secreto123"}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/login", f.login)
	mux.HandleFunc("POST /api/register", f.register)
	mux.HandleFunc("POST /api/password", f.changePassword)
	mux.HandleFunc("POST /api/logout", f.logout)
	mux.HandleFunc("POST /api/files", f.upload)
	mux.HandleFunc("GET /api/files/{id}", f.download)
	mux.HandleFunc("GET /ws", f.ws)
	f.srv = httptest.NewUnstartedServer(mux)
	f.srv.Config.ErrorLog = nil
	if tlsCfg != nil {
		f.srv.TLS = tlsCfg
	}
	if ln != nil {
		f.srv.Listener.Close()
		f.srv.Listener = ln
	}
	f.srv.StartTLS()
	t.Cleanup(f.close)
	return f
}

func (f *fakeServer) close() {
	f.dropConns()
	f.srv.Close()
}

func (f *fakeServer) addr() string { return f.srv.Listener.Addr().String() }

func (f *fakeServer) dropConns() {
	f.mu.Lock()
	conns := f.conns
	f.conns = nil
	f.mu.Unlock()
	for _, c := range conns {
		c.CloseNow()
	}
}

func fail(w http.ResponseWriter, status int, code, msg string) {
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(proto.ErrorData{Code: code, Message: msg})
}

func (f *fakeServer) login(w http.ResponseWriter, r *http.Request) {
	var req proto.LoginReq
	json.NewDecoder(r.Body).Decode(&req)
	f.mu.Lock()
	token, password := f.token, f.password
	f.mu.Unlock()
	switch {
	case req.Username == "lento":
		w.WriteHeader(http.StatusTooManyRequests) // no body: the status alone must be understood
		return
	case req.Username == "baja":
		fail(w, http.StatusForbidden, proto.ErrDisabled, "la cuenta está desactivada")
		return
	case req.Password == "temporal-1":
		json.NewEncoder(w).Encode(proto.AuthResp{Token: token, User: proto.User{ID: 1, Name: req.Username}, MustChangePassword: true})
		return
	case req.Password != password:
		fail(w, http.StatusUnauthorized, proto.ErrAuth, "usuario o contraseña incorrectos")
		return
	}
	json.NewEncoder(w).Encode(proto.AuthResp{Token: token, User: proto.User{ID: 1, Name: req.Username}})
}

// changePassword behaves like the real server at its harshest: the old token
// dies, and the sockets opened with it are closed, before the reply is sent.
func (f *fakeServer) changePassword(w http.ResponseWriter, r *http.Request) {
	if !f.authed(r) {
		fail(w, http.StatusUnauthorized, proto.ErrAuth, "token inválido")
		return
	}
	var req proto.PasswordReq
	json.NewDecoder(r.Body).Decode(&req)
	f.mu.Lock()
	ok := req.Old == f.password || req.Old == "temporal-1"
	f.mu.Unlock()
	switch {
	case !ok:
		fail(w, http.StatusForbidden, proto.ErrForbidden, "la contraseña actual no es correcta")
		return
	case len(req.New) < 8 || req.New == req.Old:
		fail(w, http.StatusBadRequest, proto.ErrBadRequest, "la contraseña nueva no sirve")
		return
	}
	f.mu.Lock()
	f.password = req.New
	f.token += "-nuevo"
	token := f.token
	f.mu.Unlock()
	f.dropConns()
	time.Sleep(50 * time.Millisecond) // let the client notice and redial before it has the new token
	json.NewEncoder(w).Encode(proto.AuthResp{Token: token, User: proto.User{ID: 1, Name: "eddy"}})
}

func (f *fakeServer) logout(w http.ResponseWriter, r *http.Request) {
	if !f.authed(r) {
		fail(w, http.StatusUnauthorized, proto.ErrAuth, "token inválido")
		return
	}
	f.mu.Lock()
	f.revoked = append(f.revoked, strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "))
	f.token = "revocado"
	f.mu.Unlock()
	w.WriteHeader(http.StatusNoContent)
}

func (f *fakeServer) register(w http.ResponseWriter, r *http.Request) {
	var req proto.RegisterReq
	json.NewDecoder(r.Body).Decode(&req)
	f.mu.Lock()
	f.lastReg = req
	f.mu.Unlock()
	if req.Invite != "abc" {
		fail(w, http.StatusForbidden, proto.ErrInvite, "código de invitación inválido")
		return
	}
	json.NewEncoder(w).Encode(proto.AuthResp{Token: testToken, User: proto.User{ID: 2, Name: strings.ToLower(req.Username)}})
}

func (f *fakeServer) authed(r *http.Request) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return r.Header.Get("Authorization") == "Bearer "+f.token
}

func (f *fakeServer) upload(w http.ResponseWriter, r *http.Request) {
	if !f.authed(r) {
		fail(w, http.StatusUnauthorized, proto.ErrAuth, "token inválido")
		return
	}
	body, _ := io.ReadAll(r.Body)
	conv, _ := strconv.ParseInt(r.URL.Query().Get("conv"), 10, 64)
	f.mu.Lock()
	f.nextID++
	id := f.nextID
	f.files[id] = body
	f.names[id] = r.URL.Query().Get("name")
	f.mu.Unlock()
	msg := proto.Message{ID: id, Conv: conv, From: 1, FromName: "eddy",
		File: &proto.File{ID: id, Name: f.names[id], Size: int64(len(body))}}
	if to, _ := strconv.ParseInt(r.URL.Query().Get("reply_to"), 10, 64); to != 0 {
		msg.Reply = &proto.Reply{ID: to, From: 2, FromName: "ana", Text: "hola"}
	}
	json.NewEncoder(w).Encode(msg)
}

func (f *fakeServer) download(w http.ResponseWriter, r *http.Request) {
	if !f.authed(r) {
		fail(w, http.StatusUnauthorized, proto.ErrAuth, "token inválido")
		return
	}
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	f.mu.Lock()
	body, ok := f.files[id]
	name := f.names[id]
	f.mu.Unlock()
	if !ok {
		fail(w, http.StatusNotFound, proto.ErrNotFound, "no existe ese archivo")
		return
	}
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", name))
	w.Write(body)
}

func (f *fakeServer) ws(w http.ResponseWriter, r *http.Request) {
	if !f.authed(r) {
		fail(w, http.StatusUnauthorized, proto.ErrAuth, "token inválido")
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	f.mu.Lock()
	f.conns = append(f.conns, c)
	f.accepted++
	n := f.accepted
	f.mu.Unlock()
	ctx := r.Context()
	write := func(typ, ref string, data any) {
		env, _ := proto.Pack(typ, ref, data)
		wsjson.Write(ctx, c, env)
	}
	write(proto.EvReady, "", proto.ReadyData{
		Me:           proto.User{ID: 1, Name: "eddy", Admin: true},
		Convs:        []proto.Conversation{{ID: 1, Kind: proto.KindChannel, Name: "general", Members: n, Joined: true}},
		Users:        []proto.User{{ID: 1, Name: "eddy", Online: true}, {ID: 2, Name: "ana"}},
		MaxFileBytes: 1 << 10,
	})
	for {
		var env proto.Envelope
		if err := wsjson.Read(ctx, c, &env); err != nil {
			return
		}
		switch env.Type {
		case proto.CmdSend:
			var d proto.SendData
			env.Unpack(&d)
			f.mu.Lock()
			f.nextID++
			id := f.nextID
			f.mu.Unlock()
			msg := proto.Message{ID: id, Conv: d.Conv, From: 1, FromName: "eddy", Text: d.Text, At: 1}
			if d.ReplyTo != 0 {
				msg.Reply = &proto.Reply{ID: d.ReplyTo, From: 2, FromName: "ana", Text: "hola"}
			}
			write(proto.EvMessage, env.Ref, msg)
		case proto.CmdEdit:
			f.note(env)
			var d proto.EditData
			env.Unpack(&d)
			write(proto.EvEdited, env.Ref, proto.Message{ID: d.Msg, Conv: 1, From: 1, FromName: "eddy", Text: d.Text, At: 1, Edited: 2})
		case proto.CmdSearch:
			f.note(env)
			var d proto.SearchReq
			env.Unpack(&d)
			write(proto.EvSearch, env.Ref, proto.SearchData{Query: d.Query, Conv: d.Conv, More: true, Next: 3,
				Messages: []proto.Message{{ID: 5, Conv: 1, From: 2, FromName: "ana", Text: "hola"}}})
		case proto.CmdMute:
			f.note(env)
			var d proto.MuteData
			env.Unpack(&d)
			write(proto.EvConv, env.Ref, proto.Conversation{ID: d.Conv, Kind: proto.KindChannel, Name: "general", Members: 2, Joined: true,
				Muted: d.On, Reads: []proto.ReadMark{{User: 2, Msg: 5}}})
		case proto.CmdRead:
			f.note(env)
			var d proto.ReadData
			env.Unpack(&d)
			// The real server tells the other members; here it is echoed so the
			// decoding of EvRead is exercised.
			write(proto.EvRead, "", proto.ReadEvent{Conv: d.Conv, User: 2, Msg: d.Msg})
		case proto.CmdHistory:
			var d proto.HistoryReq
			env.Unpack(&d)
			write(proto.EvHistory, env.Ref, proto.HistoryData{Conv: d.Conv, More: true,
				Messages: []proto.Message{{ID: 5, Conv: d.Conv, From: 2, FromName: "ana", Text: "hola"}}})
		case proto.CmdMkInvite:
			write(proto.EvInviteCode, env.Ref, proto.InviteCodeData{Code: "XYZ"})
		case proto.CmdLeave:
			var d proto.ConvRef
			env.Unpack(&d)
			write(proto.EvConvGone, env.Ref, d)
		case proto.CmdInvite:
			write(proto.EvOK, env.Ref, nil)
		case proto.CmdSessions, proto.CmdRevoke:
			f.note(env)
			write(proto.EvSessions, env.Ref, proto.SessionsData{Sessions: []proto.Session{
				{ID: 9, Created: 1000, LastSeen: 2000, Addr: "10.1.1.1", Current: true},
				{ID: 8, Created: 500, LastSeen: 600, Addr: "10.1.1.2"},
			}})
		case proto.CmdSetAdmin, proto.CmdSetDisabled:
			f.note(env)
			var d proto.SetFlagData
			env.Unpack(&d)
			if d.User == 1 {
				write(proto.EvError, env.Ref, proto.ErrorData{Code: proto.ErrForbidden, Message: "no puedes cambiar tus propios permisos"})
				break
			}
			write(proto.EvOK, env.Ref, nil)
			write(proto.EvUser, "", proto.User{ID: d.User, Name: "ana",
				Admin: env.Type == proto.CmdSetAdmin && d.On, Disabled: env.Type == proto.CmdSetDisabled && d.On})
		case proto.CmdResetPassword:
			f.note(env)
			var d proto.UserRef
			env.Unpack(&d)
			write(proto.EvTempPassword, env.Ref, proto.TempPasswordData{User: d.User, Password: "temporal-1"})
		case proto.CmdRename:
			f.note(env)
			var d proto.RenameData
			env.Unpack(&d)
			write(proto.EvConv, env.Ref, proto.Conversation{ID: d.Conv, Kind: proto.KindGroup, Name: d.Name, Members: 2, Joined: true, Admin: true})
		case proto.CmdKick:
			f.note(env)
			write(proto.EvOK, env.Ref, nil)
		case proto.CmdSetGroupAdmin:
			f.note(env)
			var d proto.GroupAdminData
			env.Unpack(&d)
			md := proto.MembersData{Conv: d.Conv, Users: []proto.User{{ID: 1, Name: "eddy"}, {ID: 2, Name: "ana", Disabled: true}}, Admins: []int64{1}}
			if d.On {
				md.Admins = append(md.Admins, d.User)
			}
			write(proto.EvMembers, env.Ref, md)
		default:
			write(proto.EvError, env.Ref, proto.ErrorData{Code: proto.ErrBadRequest, Message: "no entendí"})
		}
	}
}

// note records an administration command as "type payload".
func (f *fakeServer) note(env proto.Envelope) {
	f.mu.Lock()
	f.cmds = append(f.cmds, strings.TrimSpace(env.Type+" "+string(env.Data)))
	f.mu.Unlock()
}

func (f *fakeServer) noted() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.cmds...)
}

// trusted returns a client that already pinned the fake server.
func trusted(t *testing.T, f *fakeServer) *Client {
	t.Helper()
	c := New(f.addr(), Options{ConfigDir: t.TempDir(), Backoff: func(int) time.Duration { return 10 * time.Millisecond }})
	t.Cleanup(func() { c.Close(); c.Wait() })
	if err := c.Trust(Fingerprint(f.srv.Certificate().Raw)); err != nil {
		t.Fatal(err)
	}
	return c
}

func ctxT(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func next(t *testing.T, ch <-chan Event, typ string) Event {
	t.Helper()
	timeout := time.After(10 * time.Second)
	for {
		select {
		case ev := <-ch:
			if ev.Type == typ {
				return ev
			}
		case <-timeout:
			t.Fatalf("timeout esperando evento %q", typ)
		}
	}
}

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return st.Mode().Perm()
}

func selfSigned(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "otro"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func TestTOFUPinAcceptedThenMismatchRejected(t *testing.T) {
	f := newFakeServer(t, nil, nil)
	dir := t.TempDir()
	c := New(f.addr(), Options{ConfigDir: dir})

	// First contact: unknown certificate, with the right fingerprint.
	_, err := c.Login(ctxT(t), "eddy", "secreto123")
	var unk *UnknownCertError
	if !errors.As(err, &unk) {
		t.Fatalf("se esperaba UnknownCertError, llegó %v", err)
	}
	want := Fingerprint(f.srv.Certificate().Raw)
	if unk.Fingerprint != want {
		t.Fatalf("huella %s, se esperaba %s", unk.Fingerprint, want)
	}
	if err := c.Check(ctxT(t)); !errors.As(err, &unk) {
		t.Fatalf("Check: se esperaba UnknownCertError, llegó %v", err)
	}
	if _, err := os.Stat(sessionPath(dir)); err == nil {
		t.Fatal("no debía guardarse sesión antes de confiar")
	}

	// After pinning, the same certificate is accepted.
	if err := c.Trust(unk.Fingerprint); err != nil {
		t.Fatal(err)
	}
	if m := mode(t, pinsPath(dir)); m != 0o600 {
		t.Fatalf("known_servers con permisos %o", m)
	}
	resp, err := c.Login(ctxT(t), "eddy", "secreto123")
	if err != nil {
		t.Fatalf("login tras fijar: %v", err)
	}
	if resp.Token != testToken || c.Token() != testToken {
		t.Fatalf("token inesperado %q", resp.Token)
	}

	// Same address, different certificate: refused.
	addr := f.addr()
	f.close()
	var ln net.Listener
	for i := 0; i < 50; i++ {
		if ln, err = net.Listen("tcp", addr); err == nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err != nil {
		t.Skipf("no se pudo reusar %s: %v", addr, err)
	}
	f2 := newFakeServer(t, &tls.Config{Certificates: []tls.Certificate{selfSigned(t)}}, ln)
	c2 := New(f2.addr(), Options{ConfigDir: dir})
	_, err = c2.Login(ctxT(t), "eddy", "secreto123")
	var mis *CertMismatchError
	if !errors.As(err, &mis) {
		t.Fatalf("se esperaba CertMismatchError, llegó %v", err)
	}
	if mis.Pinned != want || mis.Got == want {
		t.Fatalf("detalle de mismatch incorrecto: %+v", mis)
	}
	// Trust must not silently replace the pin.
	if err := c2.Trust(mis.Got); !errors.As(err, &mis) {
		t.Fatalf("Trust reemplazó una huella fijada: %v", err)
	}
	// The WebSocket path refuses too (and keeps reporting it).
	c2.Resume(Session{Token: testToken})
	ch := make(chan Event, 16)
	c2.backoff = func(int) time.Duration { return time.Hour }
	c2.Start(func(ev Event) { ch <- ev })
	defer func() { c2.Close(); c2.Wait() }()
	if ev := next(t, ch, EvDisconnected); !errors.As(ev.Err, &mis) {
		t.Fatalf("ws: se esperaba CertMismatchError, llegó %v", ev.Err)
	}
}

func TestVerifiedCertificateNeedsNoPin(t *testing.T) {
	f := newFakeServer(t, nil, nil)
	pool := x509.NewCertPool()
	pool.AddCert(f.srv.Certificate())
	dir := t.TempDir()
	c := New(f.addr(), Options{ConfigDir: dir, RootCAs: pool})
	if _, err := c.Login(ctxT(t), "eddy", "secreto123"); err != nil {
		t.Fatalf("un certificado verificable debía aceptarse: %v", err)
	}
	if _, err := os.Stat(pinsPath(dir)); err == nil {
		t.Fatal("no debía fijarse nada")
	}
}

func TestLoginErrorsAndSession(t *testing.T) {
	f := newFakeServer(t, nil, nil)
	c := trusted(t, f)

	_, err := c.Login(ctxT(t), "eddy", "mala")
	var api *APIError
	if !errors.As(err, &api) || api.Code != proto.ErrAuth || api.Error() != "usuario o contraseña incorrectos" {
		t.Fatalf("error de login inesperado: %v", err)
	}
	if s, _ := LoadSession(c.Dir()); s != nil {
		t.Fatal("no debía haber sesión")
	}

	if _, err := c.Login(ctxT(t), "eddy", "secreto123"); err != nil {
		t.Fatal(err)
	}
	if m := mode(t, sessionPath(c.Dir())); m != 0o600 {
		t.Fatalf("session.json con permisos %o", m)
	}
	s, err := LoadSession(c.Dir())
	if err != nil || s == nil || s.Token != testToken || s.Username != "eddy" || s.Server != f.addr() {
		t.Fatalf("sesión guardada incorrecta: %+v %v", s, err)
	}
	if err := c.Logout(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	if s, _ := LoadSession(c.Dir()); s != nil || c.Token() != "" {
		t.Fatal("logout no borró la sesión")
	}
	// The server was told, with the token that was in use.
	f.mu.Lock()
	revoked := append([]string(nil), f.revoked...)
	f.mu.Unlock()
	if len(revoked) != 1 || revoked[0] != testToken {
		t.Fatalf("logout no llamó a /api/logout con el token: %v", revoked)
	}
	// A second logout has no token: nothing is sent.
	if err := c.Logout(ctxT(t)); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	n := len(f.revoked)
	f.mu.Unlock()
	if n != 1 {
		t.Fatalf("un logout sin sesión no debe llamar al servidor (%d llamadas)", n)
	}

	// Errors keep their code: rate limit (even without a body) and disabled.
	if _, err := c.Login(ctxT(t), "lento", "x"); !errors.As(err, &api) || api.Code != proto.ErrRateLimit || api.Status != http.StatusTooManyRequests {
		t.Fatalf("se esperaba rate_limit: %v", err)
	}
	if _, err := c.Login(ctxT(t), "baja", "x"); !errors.As(err, &api) || api.Code != proto.ErrDisabled || api.Error() != "la cuenta está desactivada" {
		t.Fatalf("se esperaba disabled: %v", err)
	}
}

func TestLogoutWithUnreachableServer(t *testing.T) {
	f := newFakeServer(t, nil, nil)
	c := trusted(t, f)
	if _, err := c.Login(ctxT(t), "eddy", "secreto123"); err != nil {
		t.Fatal(err)
	}
	f.close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := c.Logout(ctx); err != nil {
		t.Fatalf("sin servidor el logout local debe funcionar igual: %v", err)
	}
	if s, _ := LoadSession(c.Dir()); s != nil || c.Token() != "" {
		t.Fatal("la sesión local debía borrarse aunque el servidor no responda")
	}
}

func TestMustChangeAndChangePassword(t *testing.T) {
	f := newFakeServer(t, nil, nil)
	c := trusted(t, f)

	// Without a session there is nothing to change.
	var api *APIError
	if _, err := c.ChangePassword(ctxT(t), "a", "b"); !errors.As(err, &api) || api.Code != proto.ErrAuth {
		t.Fatalf("sin sesión se esperaba auth: %v", err)
	}

	// A temporary password logs in, flagged; the flag is saved with the session.
	resp, err := c.Login(ctxT(t), "eddy", "temporal-1")
	if err != nil || !resp.MustChangePassword {
		t.Fatalf("login con contraseña temporal: %+v %v", resp, err)
	}
	if s, _ := LoadSession(c.Dir()); s == nil || !s.MustChange || s.Token != testToken {
		t.Fatalf("la sesión guardada debía recordar el cambio pendiente: %+v", s)
	}

	ch := make(chan Event, 64)
	c.Start(func(ev Event) { ch <- ev })
	next(t, ch, proto.EvReady)

	// Server-side refusals come back as they are and change nothing.
	if _, err := c.ChangePassword(ctxT(t), "otra-cosa", "nueva-clave-1"); !errors.As(err, &api) || api.Code != proto.ErrForbidden {
		t.Fatalf("contraseña actual mala: %v", err)
	}
	if _, err := c.ChangePassword(ctxT(t), "temporal-1", "corta"); !errors.As(err, &api) || api.Code != proto.ErrBadRequest {
		t.Fatalf("contraseña nueva mala: %v", err)
	}
	if c.Token() != testToken {
		t.Fatal("un cambio rechazado no debe tocar el token")
	}

	// Success: fresh token in memory and on disk, flag cleared. The server
	// closed the socket of the old token; the loop must come back with the
	// new one instead of giving up with EvAuthFailed.
	resp, err = c.ChangePassword(ctxT(t), "temporal-1", "nueva-clave-1")
	if err != nil {
		t.Fatal(err)
	}
	want := testToken + "-nuevo"
	if resp.Token != want || c.Token() != want {
		t.Fatalf("token tras el cambio: resp=%q cliente=%q", resp.Token, c.Token())
	}
	s, err := LoadSession(c.Dir())
	if err != nil || s == nil || s.Token != want || s.MustChange || s.Username != "eddy" {
		t.Fatalf("sesión guardada tras el cambio: %+v %v", s, err)
	}
	if m := mode(t, sessionPath(c.Dir())); m != 0o600 {
		t.Fatalf("session.json con permisos %o", m)
	}
	timeout := time.After(10 * time.Second)
	for ready := false; !ready; {
		select {
		case ev := <-ch:
			switch ev.Type {
			case EvAuthFailed:
				t.Fatal("la conexión se rindió con el token viejo")
			case proto.EvReady:
				ready = true
			}
		case <-timeout:
			t.Fatal("la conexión no volvió tras cambiar la contraseña")
		}
	}
	if _, err := c.Send(1, "sigo aquí", 0); err != nil {
		t.Fatal(err)
	}
	if m := next(t, ch, proto.EvMessage).Data.(proto.Message); m.Text != "sigo aquí" {
		t.Fatalf("mensaje tras el cambio: %+v", m)
	}
	// HTTP calls use the new token too.
	if _, err := c.FetchFile(ctxT(t), 9999); !errors.As(err, &api) || api.Code != proto.ErrNotFound {
		t.Fatalf("con el token nuevo se esperaba not_found: %v", err)
	}
	// The old password no longer logs in; the new one does.
	if _, err := c.Login(ctxT(t), "eddy", "secreto123"); !errors.As(err, &api) || api.Code != proto.ErrAuth {
		t.Fatalf("la contraseña vieja debía fallar: %v", err)
	}
	if resp, err := c.Login(ctxT(t), "eddy", "nueva-clave-1"); err != nil || resp.MustChangePassword {
		t.Fatalf("login con la nueva: %+v %v", resp, err)
	}
}

func TestSessionsAndAdministration(t *testing.T) {
	f := newFakeServer(t, nil, nil)
	c := trusted(t, f)
	if _, err := c.Sessions(); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("sin conexión debía fallar: %v", err)
	}
	if _, err := c.Login(ctxT(t), "eddy", "secreto123"); err != nil {
		t.Fatal(err)
	}
	ch := make(chan Event, 64)
	c.Start(func(ev Event) { ch <- ev })
	next(t, ch, proto.EvReady)
	must := func(ref string, err error) string {
		t.Helper()
		if err != nil || ref == "" {
			t.Fatalf("no se pudo enviar: %q %v", ref, err)
		}
		return ref
	}

	// Sessions and revoke: both answer with the list.
	ref := must(c.Sessions())
	ev := next(t, ch, proto.EvSessions)
	ss := ev.Data.(proto.SessionsData).Sessions
	if ev.Ref != ref || len(ss) != 2 || !ss[0].Current || ss[0].ID != 9 || ss[1].Addr != "10.1.1.2" || ss[1].LastSeen != 600 || ss[1].Created != 500 {
		t.Fatalf("sesiones inesperadas: ref=%q %+v", ev.Ref, ss)
	}
	ref = must(c.Revoke(8))
	if ev = next(t, ch, proto.EvSessions); ev.Ref != ref {
		t.Fatalf("respuesta a revoke: %+v", ev)
	}
	must(c.Revoke(0))
	next(t, ch, proto.EvSessions)

	// Flags: EvOK to the sender, EvUser for everyone.
	ref = must(c.SetAdmin(2, true))
	if ev = next(t, ch, proto.EvOK); ev.Ref != ref {
		t.Fatalf("ok de set_admin: %+v", ev)
	}
	if u := next(t, ch, proto.EvUser).Data.(proto.User); u.ID != 2 || !u.Admin || u.Disabled {
		t.Fatalf("usuario tras set_admin: %+v", u)
	}
	must(c.SetDisabled(2, true))
	if u := next(t, ch, proto.EvUser).Data.(proto.User); u.ID != 2 || !u.Disabled {
		t.Fatalf("usuario tras set_disabled: %+v", u)
	}
	must(c.SetDisabled(2, false))
	if u := next(t, ch, proto.EvUser).Data.(proto.User); u.Disabled {
		t.Fatalf("usuario tras reactivar: %+v", u)
	}
	// Refused on oneself: EvError with the Ref and the code.
	ref = must(c.SetAdmin(1, false))
	ev = next(t, ch, proto.EvError)
	if e := ev.Data.(proto.ErrorData); ev.Ref != ref || e.Code != proto.ErrForbidden || e.Message == "" {
		t.Fatalf("error inesperado: %+v", ev)
	}

	ref = must(c.ResetPassword(2))
	ev = next(t, ch, proto.EvTempPassword)
	if tp := ev.Data.(proto.TempPasswordData); ev.Ref != ref || tp.User != 2 || tp.Password != "temporal-1" {
		t.Fatalf("contraseña temporal inesperada: %+v", ev)
	}

	// Group administration.
	ref = must(c.Rename(3, "equipo-nuevo"))
	ev = next(t, ch, proto.EvConv)
	if cv := ev.Data.(proto.Conversation); ev.Ref != ref || cv.ID != 3 || cv.Name != "equipo-nuevo" || !cv.Admin {
		t.Fatalf("conv tras renombrar: %+v", ev)
	}
	ref = must(c.Kick(3, 2))
	if ev = next(t, ch, proto.EvOK); ev.Ref != ref {
		t.Fatalf("ok de kick: %+v", ev)
	}
	ref = must(c.SetGroupAdmin(3, 2, true))
	ev = next(t, ch, proto.EvMembers)
	md := ev.Data.(proto.MembersData)
	if ev.Ref != ref || md.Conv != 3 || len(md.Admins) != 2 || md.Admins[1] != 2 || !md.Users[1].Disabled {
		t.Fatalf("miembros tras set_group_admin: %+v", ev)
	}
	must(c.SetGroupAdmin(3, 2, false))
	if md = next(t, ch, proto.EvMembers).Data.(proto.MembersData); len(md.Admins) != 1 {
		t.Fatalf("miembros tras quitar admin: %+v", md)
	}

	// What went over the wire is exactly the contract.
	want := []string{
		`sessions`,
		`revoke {"session":8}`,
		`revoke {"session":0}`,
		`set_admin {"user":2,"on":true}`,
		`set_disabled {"user":2,"on":true}`,
		`set_disabled {"user":2,"on":false}`,
		`set_admin {"user":1,"on":false}`,
		`reset_password {"user":2}`,
		`rename {"conv":3,"name":"equipo-nuevo"}`,
		`kick {"conv":3,"user":2}`,
		`set_group_admin {"conv":3,"user":2,"on":true}`,
		`set_group_admin {"conv":3,"user":2,"on":false}`,
	}
	got := f.noted()
	if len(got) != len(want) {
		t.Fatalf("comandos recibidos: %q", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("comando %d = %q, se esperaba %q", i, got[i], want[i])
		}
	}
}

func TestRegisterGeneratesKey(t *testing.T) {
	f := newFakeServer(t, nil, nil)
	c := trusted(t, f)

	if _, err := c.Register(ctxT(t), "Luis", "secreto123", "nope"); err == nil {
		t.Fatal("se esperaba error de invitación")
	}
	resp, err := c.Register(ctxT(t), "Luis", "secreto123", " abc ")
	if err != nil {
		t.Fatal(err)
	}
	pub, err := base64.StdEncoding.DecodeString(f.lastReg.PubKey)
	if err != nil || len(pub) != 32 {
		t.Fatalf("llave pública inválida: %q", f.lastReg.PubKey)
	}
	keyFile := c.keyPath(resp.User.Name)
	if m := mode(t, keyFile); m != 0o600 {
		t.Fatalf("llave privada con permisos %o", m)
	}
	b, _ := os.ReadFile(keyFile)
	priv, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(priv) != 32 || bytes.Equal(priv, pub) {
		t.Fatal("llave privada inválida")
	}
	if s, _ := LoadSession(c.Dir()); s == nil || s.Username != "luis" {
		t.Fatalf("sesión tras registro: %+v", s)
	}
}

func TestConnectSendReceiveReconnect(t *testing.T) {
	f := newFakeServer(t, nil, nil)
	c := trusted(t, f)
	if _, err := c.Send(1, "x", 0); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("sin conexión debía fallar: %v", err)
	}
	if _, err := c.Login(ctxT(t), "eddy", "secreto123"); err != nil {
		t.Fatal(err)
	}
	ch := make(chan Event, 64)
	c.Start(func(ev Event) { ch <- ev })

	ready := next(t, ch, proto.EvReady).Data.(proto.ReadyData)
	if ready.Me.Name != "eddy" || len(ready.Convs) != 1 || len(ready.Users) != 2 {
		t.Fatalf("ready inesperado: %+v", ready)
	}
	if c.MaxFileBytes() != 1<<10 {
		t.Fatalf("MaxFileBytes = %d", c.MaxFileBytes())
	}

	ref, err := c.Send(1, "hola mundo", 0)
	if err != nil {
		t.Fatal(err)
	}
	ev := next(t, ch, proto.EvMessage)
	msg := ev.Data.(proto.Message)
	if ev.Ref != ref || msg.Text != "hola mundo" || msg.Conv != 1 {
		t.Fatalf("mensaje inesperado: ref=%q %+v", ev.Ref, msg)
	}

	if _, err := c.History(1, 0, 50); err != nil {
		t.Fatal(err)
	}
	h := next(t, ch, proto.EvHistory).Data.(proto.HistoryData)
	if !h.More || len(h.Messages) != 1 || h.Messages[0].FromName != "ana" {
		t.Fatalf("historial inesperado: %+v", h)
	}
	c.MkInvite()
	if code := next(t, ch, proto.EvInviteCode).Data.(proto.InviteCodeData); code.Code != "XYZ" {
		t.Fatalf("código %q", code.Code)
	}
	c.Leave(7)
	if gone := next(t, ch, proto.EvConvGone).Data.(proto.ConvRef); gone.Conv != 7 {
		t.Fatalf("conv_gone %+v", gone)
	}
	ref, _ = c.Invite(1, 2)
	if ok := next(t, ch, proto.EvOK); ok.Ref != ref || ok.Data != nil {
		t.Fatalf("ok inesperado %+v", ok)
	}
	c.Channels()
	if e := next(t, ch, proto.EvError).Data.(proto.ErrorData); e.Code != proto.ErrBadRequest {
		t.Fatalf("error inesperado %+v", e)
	}

	// The server drops the socket: the client reconnects and gets a new ready.
	f.dropConns()
	next(t, ch, EvDisconnected)
	ready = next(t, ch, proto.EvReady).Data.(proto.ReadyData)
	if ready.Convs[0].Members != 2 {
		t.Fatalf("se esperaba el ready de la segunda conexión: %+v", ready.Convs[0])
	}
	if _, err := c.Send(1, "de vuelta", 0); err != nil {
		t.Fatal(err)
	}
	if m := next(t, ch, proto.EvMessage).Data.(proto.Message); m.Text != "de vuelta" {
		t.Fatalf("mensaje tras reconectar: %+v", m)
	}

	c.Close()
	c.Wait()
	if _, err := c.Send(1, "x", 0); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("tras Close debía fallar: %v", err)
	}
}

// Replies, edits, search, mute and read marks: the commands carry the right
// payload and their events are decoded into the typed values.
func TestReplyEditSearchMuteRead(t *testing.T) {
	f := newFakeServer(t, nil, nil)
	c := trusted(t, f)
	if _, err := c.Login(ctxT(t), "eddy", "secreto123"); err != nil {
		t.Fatal(err)
	}
	ch := make(chan Event, 64)
	c.Start(func(ev Event) { ch <- ev })
	defer func() { c.Close(); c.Wait() }()
	next(t, ch, proto.EvReady)

	ref, err := c.Send(1, "línea uno\nlínea dos", 5)
	if err != nil {
		t.Fatal(err)
	}
	ev := next(t, ch, proto.EvMessage)
	msg := ev.Data.(proto.Message)
	if ev.Ref != ref || msg.Text != "línea uno\nlínea dos" || msg.Reply == nil || msg.Reply.ID != 5 || msg.Reply.FromName != "ana" {
		t.Fatalf("respuesta inesperada: %+v (reply %+v)", msg, msg.Reply)
	}
	c.Send(1, "sin cita", 0)
	if m := next(t, ch, proto.EvMessage).Data.(proto.Message); m.Reply != nil {
		t.Fatalf("un mensaje normal no lleva cita: %+v", m.Reply)
	}

	ref, err = c.Edit(msg.ID, "corregido")
	if err != nil {
		t.Fatal(err)
	}
	ev = next(t, ch, proto.EvEdited)
	if ed, ok := ev.Data.(proto.Message); !ok || ev.Ref != ref || ed.ID != msg.ID || ed.Text != "corregido" || ed.Edited == 0 {
		t.Fatalf("edición inesperada: %+v", ev)
	}

	ref, err = c.Search("hol", 1, 9, 20)
	if err != nil {
		t.Fatal(err)
	}
	ev = next(t, ch, proto.EvSearch)
	if sd, ok := ev.Data.(proto.SearchData); !ok || ev.Ref != ref || sd.Query != "hol" || sd.Conv != 1 || !sd.More || sd.Next != 3 || len(sd.Messages) != 1 {
		t.Fatalf("búsqueda inesperada: %+v", ev)
	}

	ref, err = c.Mute(1, true)
	if err != nil {
		t.Fatal(err)
	}
	ev = next(t, ch, proto.EvConv)
	if cv, ok := ev.Data.(proto.Conversation); !ok || ev.Ref != ref || !cv.Muted || len(cv.Reads) != 1 || cv.Reads[0] != (proto.ReadMark{User: 2, Msg: 5}) {
		t.Fatalf("conv tras silenciar: %+v", ev)
	}
	c.Mute(1, false)
	if cv := next(t, ch, proto.EvConv).Data.(proto.Conversation); cv.Muted {
		t.Fatalf("conv tras quitar el silencio: %+v", cv)
	}

	if _, err := c.Read(1, 7); err != nil {
		t.Fatal(err)
	}
	if rd, ok := next(t, ch, proto.EvRead).Data.(proto.ReadEvent); !ok || rd != (proto.ReadEvent{Conv: 1, User: 2, Msg: 7}) {
		t.Fatalf("read inesperado: %+v", rd)
	}

	want := []string{
		`edit {"msg":` + strconv.FormatInt(msg.ID, 10) + `,"text":"corregido"}`,
		`search {"query":"hol","conv":1,"before":9,"limit":20}`,
		`mute {"conv":1,"on":true}`,
		`mute {"conv":1,"on":false}`,
		`read {"conv":1,"msg":7}`,
	}
	got := f.noted()
	if len(got) != len(want) {
		t.Fatalf("comandos: %q", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("comando %d: %q, se esperaba %q", i, got[i], want[i])
		}
	}

	// A file can answer a message too: reply_to travels in the query.
	path := filepath.Join(t.TempDir(), "foto.png")
	os.WriteFile(path, []byte("png"), 0o644)
	up, err := c.UploadFile(ctxT(t), 1, path, 5)
	if err != nil || up.Reply == nil || up.Reply.ID != 5 {
		t.Fatalf("subida con cita: %+v %v", up, err)
	}
	if up, err = c.UploadFile(ctxT(t), 1, path, 0); err != nil || up.Reply != nil {
		t.Fatalf("subida sin cita: %+v %v", up, err)
	}
}

func TestSettings(t *testing.T) {
	dir := t.TempDir()
	if s, err := LoadSettings(dir); err != nil || s.NoNotify {
		t.Fatalf("sin archivo se esperan los valores por defecto: %+v %v", s, err)
	}
	if err := SaveSettings(dir, Settings{NoNotify: true}); err != nil {
		t.Fatal(err)
	}
	if s, err := LoadSettings(dir); err != nil || !s.NoNotify {
		t.Fatalf("no se guardó: %+v %v", s, err)
	}
	if mode(t, filepath.Join(dir, "settings.json")) != 0o600 {
		t.Error("settings.json debe ser privado")
	}
	os.WriteFile(filepath.Join(dir, "settings.json"), []byte("{roto"), 0o600)
	if s, err := LoadSettings(dir); err == nil || s.NoNotify {
		t.Fatalf("un archivo roto da error y valores por defecto: %+v %v", s, err)
	}
	for v, want := range map[string]bool{"": false, "1": false, "0": true, "off": true, "false": true, "no": true} {
		t.Setenv(EnvNotify, v)
		if NotifyForcedOff() != want {
			t.Errorf("%s=%q: NotifyForcedOff = %v", EnvNotify, v, !want)
		}
	}
}

func TestRejectedTokenStopsLoop(t *testing.T) {
	f := newFakeServer(t, nil, nil)
	c := trusted(t, f)
	c.Resume(Session{Token: "viejo"})
	ch := make(chan Event, 16)
	c.Start(func(ev Event) { ch <- ev })
	next(t, ch, EvAuthFailed)
	c.Wait() // the loop must have stopped on its own
}

func TestUploadDownload(t *testing.T) {
	f := newFakeServer(t, nil, nil)
	c := trusted(t, f)
	if _, err := c.Login(ctxT(t), "eddy", "secreto123"); err != nil {
		t.Fatal(err)
	}
	ch := make(chan Event, 16)
	c.Start(func(ev Event) { ch <- ev })
	next(t, ch, proto.EvReady) // learn the 1 KiB limit

	src := t.TempDir()
	content := bytes.Repeat([]byte("termchat "), 100) // 900 bytes
	path := filepath.Join(src, "notas finales.txt")
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	msg, err := c.UploadFile(ctxT(t), 1, path, 0)
	if err != nil {
		t.Fatal(err)
	}
	if msg.File == nil || msg.File.Name != "notas finales.txt" || msg.File.Size != int64(len(content)) || msg.Conv != 1 {
		t.Fatalf("mensaje de archivo inesperado: %+v", msg)
	}

	dest := filepath.Join(t.TempDir(), "descargas")
	p1, err := c.DownloadFile(ctxT(t), msg.File.ID, dest)
	if err != nil {
		t.Fatal(err)
	}
	p2, err := c.DownloadFile(ctxT(t), msg.File.ID, dest)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(p1) != "notas finales.txt" || filepath.Base(p2) != "notas finales (1).txt" {
		t.Fatalf("nombres inesperados: %q %q", p1, p2)
	}
	for _, p := range []string{p1, p2} {
		got, _ := os.ReadFile(p)
		if !bytes.Equal(got, content) {
			t.Fatalf("contenido distinto en %s", p)
		}
	}

	// In-memory fetch: same bytes, same auth path.
	mem, err := c.FetchFile(ctxT(t), msg.File.ID)
	if err != nil || !bytes.Equal(mem, content) {
		t.Fatalf("FetchFile: %v (%d bytes)", err, len(mem))
	}
	if _, err := c.FetchFile(ctxT(t), 9999); err == nil {
		t.Fatal("FetchFile de un archivo inexistente debía fallar")
	}
	anon := New(f.addr(), Options{ConfigDir: c.Dir()})
	if _, err := anon.FetchFile(ctxT(t), msg.File.ID); err == nil {
		t.Fatal("FetchFile sin token debía fallar")
	}

	// Over the limit: refused locally, nothing is sent.
	big := filepath.Join(src, "grande.bin")
	os.WriteFile(big, make([]byte, 2<<10), 0o644)
	_, err = c.UploadFile(ctxT(t), 1, big, 0)
	var api *APIError
	if !errors.As(err, &api) || api.Code != proto.ErrTooLarge {
		t.Fatalf("se esperaba too_large, llegó %v", err)
	}
	if _, err := c.UploadFile(ctxT(t), 1, filepath.Join(src, "no-existe"), 0); err == nil {
		t.Fatal("se esperaba error por archivo inexistente")
	}
	if _, err := c.UploadFile(ctxT(t), 1, src, 0); err == nil {
		t.Fatal("se esperaba error por carpeta")
	}
	if _, err := c.DownloadFile(ctxT(t), 9999, dest); !errors.As(err, &api) || api.Code != proto.ErrNotFound {
		t.Fatalf("se esperaba not_found, llegó %v", err)
	}
}

func TestHelpers(t *testing.T) {
	home, _ := os.UserHomeDir()
	for in, want := range map[string]string{
		"~/a b.txt":          filepath.Join(home, "a b.txt"),
		`/tmp/con\ espacio`:  "/tmp/con espacio",
		`"/tmp/entre comas"`: "/tmp/entre comas",
		"  /tmp/x  ":         "/tmp/x",
	} {
		if got := ExpandPath(in); got != want {
			t.Errorf("ExpandPath(%q) = %q, se esperaba %q", in, got, want)
		}
	}
	for in, want := range map[string]string{
		"":                 DefaultServer,
		"chat.example.com": "chat.example.com:8443",
		"https://h:9000/":  "h:9000",
		"10.0.0.2:8443":    "10.0.0.2:8443",
	} {
		if got := NormalizeServer(in); got != want {
			t.Errorf("NormalizeServer(%q) = %q, se esperaba %q", in, got, want)
		}
	}
	for in, want := range map[int64]string{0: "0 B", 900: "900 B", 1024: "1 KB", 225280: "220 KB", 1536000: "1.5 MB", 25 << 20: "25 MB"} {
		if got := HumanSize(in); got != want {
			t.Errorf("HumanSize(%d) = %q, se esperaba %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"../../etc/passwd": "passwd", `c:\x\y.txt`: "y.txt", "..": "", "ok.pdf": "ok.pdf"} {
		if got := safeName(in); got != want {
			t.Errorf("safeName(%q) = %q, se esperaba %q", in, got, want)
		}
	}
	t.Setenv(EnvConfigDir, "/tmp/otro")
	if ConfigDir() != "/tmp/otro" {
		t.Error("TERMCHAT_CONFIG_DIR no se respetó")
	}
}
