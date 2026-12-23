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

	"termchat/internal/proto"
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
}

func newFakeServer(t *testing.T, tlsCfg *tls.Config, ln net.Listener) *fakeServer {
	t.Helper()
	f := &fakeServer{t: t, files: map[int64][]byte{}, names: map[int64]string{}, nextID: 100}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/login", f.login)
	mux.HandleFunc("POST /api/register", f.register)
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
	if req.Password != "secreto123" {
		fail(w, http.StatusUnauthorized, proto.ErrAuth, "usuario o contraseña incorrectos")
		return
	}
	json.NewEncoder(w).Encode(proto.AuthResp{Token: testToken, User: proto.User{ID: 1, Name: req.Username}})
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

func authed(r *http.Request) bool { return r.Header.Get("Authorization") == "Bearer "+testToken }

func (f *fakeServer) upload(w http.ResponseWriter, r *http.Request) {
	if !authed(r) {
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
	json.NewEncoder(w).Encode(proto.Message{ID: id, Conv: conv, From: 1, FromName: "eddy",
		File: &proto.File{ID: id, Name: f.names[id], Size: int64(len(body))}})
}

func (f *fakeServer) download(w http.ResponseWriter, r *http.Request) {
	if !authed(r) {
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
	if !authed(r) {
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
			write(proto.EvMessage, env.Ref, proto.Message{ID: id, Conv: d.Conv, From: 1, FromName: "eddy", Text: d.Text, At: 1})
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
		default:
			write(proto.EvError, env.Ref, proto.ErrorData{Code: proto.ErrBadRequest, Message: "no entendí"})
		}
	}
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
	if err := c.Logout(); err != nil {
		t.Fatal(err)
	}
	if s, _ := LoadSession(c.Dir()); s != nil || c.Token() != "" {
		t.Fatal("logout no borró la sesión")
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
	if _, err := c.Send(1, "x"); !errors.Is(err, ErrNotConnected) {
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

	ref, err := c.Send(1, "hola mundo")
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
	if _, err := c.Send(1, "de vuelta"); err != nil {
		t.Fatal(err)
	}
	if m := next(t, ch, proto.EvMessage).Data.(proto.Message); m.Text != "de vuelta" {
		t.Fatalf("mensaje tras reconectar: %+v", m)
	}

	c.Close()
	c.Wait()
	if _, err := c.Send(1, "x"); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("tras Close debía fallar: %v", err)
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
	msg, err := c.UploadFile(ctxT(t), 1, path)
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
	_, err = c.UploadFile(ctxT(t), 1, big)
	var api *APIError
	if !errors.As(err, &api) || api.Code != proto.ErrTooLarge {
		t.Fatalf("se esperaba too_large, llegó %v", err)
	}
	if _, err := c.UploadFile(ctxT(t), 1, filepath.Join(src, "no-existe")); err == nil {
		t.Fatal("se esperaba error por archivo inexistente")
	}
	if _, err := c.UploadFile(ctxT(t), 1, src); err == nil {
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
