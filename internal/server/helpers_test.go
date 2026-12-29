package server

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/eddyv73/termchat/internal/proto"
)

const testPass = "contrasena-segura"

var cheapArgon = &ArgonParams{Time: 1, Memory: 64, Threads: 1}

func testKey() []byte { return bytes.Repeat([]byte{7}, 32) }

type env struct {
	t   *testing.T
	srv *Server
	ts  *httptest.Server
	dir string
}

func newEnv(t *testing.T, mod func(*Config)) *env {
	t.Helper()
	return newEnvAt(t, t.TempDir(), mod)
}

// newEnvAt starts a server on an existing data directory.
func newEnvAt(t *testing.T, dir string, mod func(*Config)) *env {
	t.Helper()
	cfg := Config{DataDir: dir, MasterKey: testKey(), AuthPerMinute: -1, Argon: cheapArgon}
	if mod != nil {
		mod(&cfg)
	}
	if cfg.Logger == nil && testing.Verbose() {
		cfg.Logger = log.New(testWriter{t}, "srv: ", 0)
	}
	srv, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	ts := httptest.NewUnstartedServer(srv.Handler())
	ts.TLS = &tls.Config{MinVersion: tls.VersionTLS13}
	ts.StartTLS()
	e := &env{t: t, srv: srv, ts: ts, dir: dir}
	t.Cleanup(e.stop)
	return e
}

// stop shuts the server down; safe to call more than once.
func (e *env) stop() {
	e.srv.Close()
	e.ts.Close()
}

func logTo(w io.Writer) *log.Logger { return log.New(w, "", 0) }

// postJSON returns the status and decodes the body into out (success) or
// into the returned ErrorData (failure).
func (e *env) postJSON(path string, in, out any) (int, proto.ErrorData) {
	e.t.Helper()
	b, _ := json.Marshal(in)
	resp, err := e.ts.Client().Post(e.ts.URL+path, "application/json", bytes.NewReader(b))
	if err != nil {
		e.t.Fatalf("POST %s: %v", path, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	var ed proto.ErrorData
	if resp.StatusCode/100 == 2 {
		if err := json.Unmarshal(body, out); err != nil {
			e.t.Fatalf("POST %s: respuesta inválida %q: %v", path, body, err)
		}
	} else if err := json.Unmarshal(body, &ed); err != nil || ed.Code == "" {
		e.t.Fatalf("POST %s: error sin ErrorData (%d): %q", path, resp.StatusCode, body)
	}
	return resp.StatusCode, ed
}

func (e *env) tryRegister(name, invite string) (proto.AuthResp, int, proto.ErrorData) {
	var a proto.AuthResp
	st, ed := e.postJSON("/api/register", proto.RegisterReq{Username: name, Password: testPass, Invite: invite}, &a)
	return a, st, ed
}

// register creates a user, minting an invite through admin when given.
func (e *env) register(name string, admin *wsClient) proto.AuthResp {
	e.t.Helper()
	invite := ""
	if admin != nil {
		invite = admin.mkInvite()
	}
	a, st, ed := e.tryRegister(name, invite)
	if st != 200 {
		e.t.Fatalf("registro de %s: %d %+v", name, st, ed)
	}
	return a
}

func (e *env) upload(token string, conv int64, name string, data []byte) (*http.Response, []byte) {
	e.t.Helper()
	u := fmt.Sprintf("%s/api/files?conv=%d&name=%s", e.ts.URL, conv, url.QueryEscape(name))
	req, _ := http.NewRequest(http.MethodPost, u, bytes.NewReader(data))
	req.Header.Set("Authorization", "Bearer "+token)
	return e.do(req)
}

func (e *env) download(token string, file int64) (*http.Response, []byte) {
	e.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, fmt.Sprintf("%s/api/files/%d", e.ts.URL, file), nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return e.do(req)
}

func (e *env) do(req *http.Request) (*http.Response, []byte) {
	e.t.Helper()
	resp, err := e.ts.Client().Do(req)
	if err != nil {
		e.t.Fatalf("%s %s: %v", req.Method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	return resp, body
}

func errCode(t *testing.T, body []byte) string {
	t.Helper()
	var ed proto.ErrorData
	if err := json.Unmarshal(body, &ed); err != nil {
		t.Fatalf("cuerpo de error inválido: %q", body)
	}
	return ed.Code
}

// wsClient is a test WebSocket client with a backlog, so tests can wait
// for a specific event without losing the ones that arrive around it.
type wsClient struct {
	t     *testing.T
	c     *websocket.Conn
	ready proto.ReadyData

	mu      sync.Mutex
	backlog []proto.Envelope
	wake    chan struct{}
	done    chan struct{}
	readErr error // why readLoop ended; valid once done is closed
}

var refSeq atomic.Int64

func (e *env) dial(token string) *wsClient {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	u := "wss" + strings.TrimPrefix(e.ts.URL, "https") + "/ws"
	c, _, err := websocket.Dial(ctx, u, &websocket.DialOptions{
		HTTPClient: e.ts.Client(),
		HTTPHeader: http.Header{"Authorization": {"Bearer " + token}},
	})
	if err != nil {
		e.t.Fatalf("dial: %v", err)
	}
	c.SetReadLimit(8 << 20)
	w := &wsClient{t: e.t, c: c, wake: make(chan struct{}, 1), done: make(chan struct{})}
	// The contract says EvReady is the very first frame.
	_, data, err := c.Read(ctx)
	if err != nil {
		e.t.Fatalf("leyendo ready: %v", err)
	}
	var first proto.Envelope
	if err := json.Unmarshal(data, &first); err != nil || first.Type != proto.EvReady {
		e.t.Fatalf("la primera trama no es ready: %s", data)
	}
	if err := first.Unpack(&w.ready); err != nil {
		e.t.Fatalf("ready inválido: %v", err)
	}
	go w.readLoop()
	e.t.Cleanup(w.close)
	return w
}

func (w *wsClient) readLoop() {
	defer close(w.done)
	for {
		_, data, err := w.c.Read(context.Background())
		if err != nil {
			w.readErr = err
			return
		}
		var ev proto.Envelope
		if json.Unmarshal(data, &ev) != nil {
			continue
		}
		w.mu.Lock()
		w.backlog = append(w.backlog, ev)
		w.mu.Unlock()
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
}

func (w *wsClient) close() { w.c.CloseNow(); <-w.done }

func (w *wsClient) send(typ, ref string, data any) {
	w.t.Helper()
	ev, err := proto.Pack(typ, ref, data)
	if err != nil {
		w.t.Fatal(err)
	}
	b, _ := json.Marshal(ev)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := w.c.Write(ctx, websocket.MessageText, b); err != nil {
		w.t.Fatalf("write: %v", err)
	}
}

// take removes and returns the first backlog event matching pred.
func (w *wsClient) take(pred func(proto.Envelope) bool, wait time.Duration) (proto.Envelope, bool) {
	deadline := time.After(wait)
	for {
		w.mu.Lock()
		for i, ev := range w.backlog {
			if pred(ev) {
				w.backlog = append(w.backlog[:i:i], w.backlog[i+1:]...)
				w.mu.Unlock()
				return ev, true
			}
		}
		w.mu.Unlock()
		select {
		case <-w.wake:
		case <-time.After(20 * time.Millisecond):
		case <-deadline:
			return proto.Envelope{}, false
		}
	}
}

// expect waits for the next event of the given type.
func (w *wsClient) expect(typ string) proto.Envelope {
	w.t.Helper()
	ev, ok := w.take(func(e proto.Envelope) bool { return e.Type == typ }, 5*time.Second)
	if !ok {
		w.t.Fatalf("no llegó el evento %q", typ)
	}
	return ev
}

// never asserts that no event of the given type shows up.
func (w *wsClient) never(typ string) {
	w.t.Helper()
	if ev, ok := w.take(func(e proto.Envelope) bool { return e.Type == typ }, 200*time.Millisecond); ok {
		w.t.Fatalf("llegó un evento %q inesperado: %s", typ, ev.Data)
	}
}

// req sends a command and returns the server's direct reply (same Ref).
func (w *wsClient) req(typ string, data any) proto.Envelope {
	w.t.Helper()
	ref := fmt.Sprintf("r%d", refSeq.Add(1))
	w.send(typ, ref, data)
	ev, ok := w.take(func(e proto.Envelope) bool { return e.Ref == ref }, 5*time.Second)
	if !ok {
		w.t.Fatalf("sin respuesta a %q", typ)
	}
	return ev
}

// ok sends a command that must succeed with the given reply type.
func (w *wsClient) ok(typ string, data any, wantType string, out any) {
	w.t.Helper()
	ev := w.req(typ, data)
	if ev.Type != wantType {
		w.t.Fatalf("%s: se esperaba %q, llegó %q %s", typ, wantType, ev.Type, ev.Data)
	}
	if out != nil {
		if err := ev.Unpack(out); err != nil {
			w.t.Fatalf("%s: respuesta inválida: %v", typ, err)
		}
	}
}

// fail sends a command that must be rejected with the given error code.
func (w *wsClient) fail(typ string, data any, wantCode string) {
	w.t.Helper()
	ev := w.req(typ, data)
	if ev.Type != proto.EvError {
		w.t.Fatalf("%s: se esperaba error %q, llegó %q %s", typ, wantCode, ev.Type, ev.Data)
	}
	var ed proto.ErrorData
	ev.Unpack(&ed)
	if ed.Code != wantCode {
		w.t.Fatalf("%s: se esperaba error %q, llegó %q (%s)", typ, wantCode, ed.Code, ed.Message)
	}
	if ed.Message == "" {
		w.t.Fatalf("%s: error sin mensaje", typ)
	}
}

func (w *wsClient) mkInvite() string {
	w.t.Helper()
	var ic proto.InviteCodeData
	w.ok(proto.CmdMkInvite, nil, proto.EvInviteCode, &ic)
	return ic.Code
}

func (w *wsClient) sendText(conv int64, text string) proto.Message {
	w.t.Helper()
	var m proto.Message
	w.ok(proto.CmdSend, proto.SendData{Conv: conv, Text: text}, proto.EvMessage, &m)
	return m
}

func (w *wsClient) history(conv, before int64, limit int) proto.HistoryData {
	w.t.Helper()
	var h proto.HistoryData
	w.ok(proto.CmdHistory, proto.HistoryReq{Conv: conv, Before: before, Limit: limit}, proto.EvHistory, &h)
	return h
}

func (w *wsClient) create(kind, name string, members ...int64) proto.Conversation {
	w.t.Helper()
	var c proto.Conversation
	w.ok(proto.CmdCreate, proto.CreateData{Kind: kind, Name: name, Members: members}, proto.EvConv, &c)
	return c
}

// general returns the ID of #general from the ready frame.
func (w *wsClient) general() int64 {
	w.t.Helper()
	for _, c := range w.ready.Convs {
		if c.Kind == proto.KindChannel && c.Name == proto.GeneralChannel {
			return c.ID
		}
	}
	w.t.Fatal("#general no está en ready")
	return 0
}

func (w *wsClient) conv(id int64) (proto.Conversation, bool) {
	for _, c := range w.ready.Convs {
		if c.ID == id {
			return c, true
		}
	}
	return proto.Conversation{}, false
}

// trio registers an admin and two regular users, all connected.
type trio struct {
	ana, beto, caro    proto.AuthResp
	wAna, wBeto, wCaro *wsClient
}

func (e *env) trio() *trio {
	e.t.Helper()
	x := &trio{}
	x.ana = e.register("ana", nil)
	x.wAna = e.dial(x.ana.Token)
	x.beto = e.register("beto", x.wAna)
	x.caro = e.register("caro", x.wAna)
	x.wBeto = e.dial(x.beto.Token)
	x.wCaro = e.dial(x.caro.Token)
	return x
}

// convEv waits for the next EvConv about one specific conversation.
func (w *wsClient) convEv(id int64) proto.Conversation {
	w.t.Helper()
	var c proto.Conversation
	_, ok := w.take(func(e proto.Envelope) bool {
		if e.Type != proto.EvConv {
			return false
		}
		var got proto.Conversation
		if e.Unpack(&got) != nil || got.ID != id {
			return false
		}
		c = got
		return true
	}, 5*time.Second)
	if !ok {
		w.t.Fatalf("no llegó EvConv de la conversación %d", id)
	}
	return c
}

// drain discards the events of one type that have already arrived.
func (w *wsClient) drain(typ string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	kept := w.backlog[:0]
	for _, ev := range w.backlog {
		if ev.Type != typ {
			kept = append(kept, ev)
		}
	}
	w.backlog = kept
}

// waitClosed asserts that the server closes this socket, with the status
// it uses for sessions that are over.
func (w *wsClient) waitClosed() {
	w.t.Helper()
	select {
	case <-w.done:
	case <-time.After(5 * time.Second):
		w.t.Fatal("el servidor no cerró el socket")
	}
	if st := websocket.CloseStatus(w.readErr); st != websocket.StatusPolicyViolation {
		w.t.Fatalf("cierre con estado %v (%v); se esperaba policy violation", st, w.readErr)
	}
}

// stillOpen asserts that the socket works: a command gets its reply.
func (w *wsClient) stillOpen() {
	w.t.Helper()
	w.ok(proto.CmdChannels, nil, proto.EvChannels, nil)
}

// dialFail attempts a WebSocket handshake that the server must reject and
// returns the HTTP status and error code.
func (e *env) dialFail(token string) (int, string) {
	e.t.Helper()
	req, _ := http.NewRequest(http.MethodGet, e.ts.URL+"/ws", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	resp, body := e.do(req)
	return resp.StatusCode, errCode(e.t, body)
}

// authPost posts JSON with a bearer token.
func (e *env) authPost(token, path string, in, out any) (int, proto.ErrorData) {
	e.t.Helper()
	b, _ := json.Marshal(in)
	req, _ := http.NewRequest(http.MethodPost, e.ts.URL+path, bytes.NewReader(b))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, body := e.do(req)
	var ed proto.ErrorData
	switch {
	case resp.StatusCode == http.StatusNoContent:
	case resp.StatusCode/100 == 2:
		if err := json.Unmarshal(body, out); err != nil {
			e.t.Fatalf("POST %s: respuesta inválida %q: %v", path, body, err)
		}
	default:
		if err := json.Unmarshal(body, &ed); err != nil || ed.Code == "" || ed.Message == "" {
			e.t.Fatalf("POST %s: error sin ErrorData (%d): %q", path, resp.StatusCode, body)
		}
	}
	return resp.StatusCode, ed
}

func (e *env) login(name, pass string) (proto.AuthResp, int, proto.ErrorData) {
	e.t.Helper()
	var a proto.AuthResp
	st, ed := e.postJSON("/api/login", proto.LoginReq{Username: name, Password: pass}, &a)
	return a, st, ed
}

func (e *env) mustLogin(name, pass string) proto.AuthResp {
	e.t.Helper()
	a, st, ed := e.login(name, pass)
	if st != 200 {
		e.t.Fatalf("login de %s: %d %+v", name, st, ed)
	}
	return a
}

// tokenStatus probes a token against an authenticated endpoint and returns
// the HTTP status and error code (404 not_found means the token is good).
func (e *env) tokenStatus(token string) (int, string) {
	e.t.Helper()
	resp, body := e.download(token, 999999)
	return resp.StatusCode, errCode(e.t, body)
}

func (e *env) wantToken(token string, alive bool) {
	e.t.Helper()
	st, code := e.tokenStatus(token)
	if alive && st != 404 {
		e.t.Fatalf("el token debía seguir vivo: %d %s", st, code)
	}
	if !alive && (st != 401 || code != proto.ErrAuth) {
		e.t.Fatalf("el token debía estar revocado (401 auth): %d %s", st, code)
	}
}

// fakeClock is an adjustable clock for Config.Now.
type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func newFakeClock() *fakeClock { return &fakeClock{t: time.Now()} }

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) add(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

// userEv waits for the next EvUser about one specific user.
func (w *wsClient) userEv(id int64) proto.User {
	w.t.Helper()
	var u proto.User
	_, ok := w.take(func(e proto.Envelope) bool {
		if e.Type != proto.EvUser {
			return false
		}
		var got proto.User
		if e.Unpack(&got) != nil || got.ID != id {
			return false
		}
		u = got
		return true
	}, 5*time.Second)
	if !ok {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.t.Fatalf("no llegó EvUser del usuario %d; pendientes: %+v; err=%v", id, w.backlog, w.readErr)
	}
	return u
}

func (w *wsClient) members(conv int64) proto.MembersData {
	w.t.Helper()
	var md proto.MembersData
	w.ok(proto.CmdMembers, proto.ConvRef{Conv: conv}, proto.EvMembers, &md)
	return md
}

func (w *wsClient) sessions() []proto.Session {
	w.t.Helper()
	var sd proto.SessionsData
	w.ok(proto.CmdSessions, nil, proto.EvSessions, &sd)
	return sd.Sessions
}

func sameIDs(got []int64, want ...int64) bool {
	if len(got) != len(want) {
		return false
	}
	seen := map[int64]int{}
	for _, id := range got {
		seen[id]++
	}
	for _, id := range want {
		seen[id]--
	}
	for _, n := range seen {
		if n != 0 {
			return false
		}
	}
	return true
}

// settle discards the given event types that were sent to this client so
// far. Frames are ordered per connection, so after a round trip everything
// the server queued before it has arrived.
func (w *wsClient) settle(types ...string) {
	w.t.Helper()
	w.stillOpen()
	for _, typ := range types {
		w.drain(typ)
	}
}

func settleAll(types []string, ws ...*wsClient) {
	for _, w := range ws {
		w.t.Helper()
		w.settle(types...)
	}
}

// testWriter sends server logs to the test log (go test -v).
type testWriter struct{ t *testing.T }

func (w testWriter) Write(p []byte) (int, error) {
	w.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}
