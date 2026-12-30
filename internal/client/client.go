package client

import (
	"bytes"
	"context"
	"crypto/ecdh"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/eddyv73/termchat/internal/proto"
)

// Local event types, delivered next to the proto.Ev* ones.
const (
	EvConnecting   = "_connecting"   // a (re)connection attempt starts
	EvDisconnected = "_disconnected" // the connection dropped; Err says why; a retry follows
	EvAuthFailed   = "_auth_failed"  // the token was rejected; the loop stops
)

// Event is one decoded server frame or a local connection-state change.
// Data holds the typed payload for Type (for example proto.ReadyData for
// proto.EvReady, proto.Message for proto.EvMessage and proto.EvEdited,
// proto.ConvRef for proto.EvConvGone); it is nil for payload-less events.
// Several types share a payload type, so handlers must look at Type too.
type Event struct {
	Type string
	Ref  string
	Data any
	Err  error
}

// ErrNotConnected is returned by commands sent while offline.
var ErrNotConnected = errors.New("sin conexión con el servidor")

// APIError is a failure reported by the server (or detected locally with the
// same vocabulary, such as a file over the size limit).
type APIError struct {
	Status  int
	Code    string
	Message string
}

func (e *APIError) Error() string {
	if e.Message != "" {
		return e.Message
	}
	return fmt.Sprintf("error del servidor (%d %s)", e.Status, e.Code)
}

// Options tune a Client. The zero value is fine.
type Options struct {
	// ConfigDir defaults to ConfigDir().
	ConfigDir string
	// RootCAs replaces the system roots for normal verification.
	RootCAs *x509.CertPool
	// Backoff returns the wait before reconnect attempt n (starting at 0).
	Backoff func(attempt int) time.Duration
}

// Client talks to one termchat server.
type Client struct {
	server  string
	dir     string
	roots   *x509.CertPool
	http    *http.Client
	backoff func(int) time.Duration

	pinMu sync.Mutex
	// authMu is held while the token is being replaced on the server
	// (ChangePassword), so a reconnection never dials with the old one.
	authMu sync.RWMutex

	mu       sync.Mutex
	token    string
	username string
	conn     *websocket.Conn
	cancel   context.CancelFunc
	done     chan struct{}

	refN    atomic.Uint64
	maxFile atomic.Int64
}

// New creates a client for server ("host:port").
func New(server string, opts Options) *Client {
	c := &Client{
		server:  NormalizeServer(server),
		dir:     opts.ConfigDir,
		roots:   opts.RootCAs,
		backoff: opts.Backoff,
	}
	if c.dir == "" {
		c.dir = ConfigDir()
	}
	if c.backoff == nil {
		c.backoff = defaultBackoff
	}
	tr := &http.Transport{
		TLSClientConfig: &tls.Config{
			MinVersion: tls.VersionTLS13,
			// Verification is done in verifyConnection, which adds
			// trust-on-first-use on top of the normal chain check.
			InsecureSkipVerify: true,
			VerifyConnection:   c.verifyConnection,
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
		ForceAttemptHTTP2:     false,
	}
	c.http = &http.Client{Transport: tr}
	return c
}

func defaultBackoff(attempt int) time.Duration {
	d := time.Second << min(attempt, 5)
	return min(d, 30*time.Second)
}

// Server returns the normalized "host:port".
func (c *Client) Server() string { return c.server }

// Dir returns the configuration directory in use.
func (c *Client) Dir() string { return c.dir }

// MaxFileBytes is the upload limit announced by the server in its last
// EvReady (0 when unknown).
func (c *Client) MaxFileBytes() int64 { return c.maxFile.Load() }

// Resume installs a saved session's token.
func (c *Client) Resume(s Session) {
	c.mu.Lock()
	c.token, c.username = s.Token, s.Username
	c.mu.Unlock()
}

// Token returns the current session token.
func (c *Client) Token() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token
}

func (c *Client) url(path string) string { return "https://" + c.server + path }

// trustError digs a trust failure out of a wrapped transport error.
func trustError(err error) error {
	var unk *UnknownCertError
	if errors.As(err, &unk) {
		return unk
	}
	var mis *CertMismatchError
	if errors.As(err, &mis) {
		return mis
	}
	return nil
}

func (c *Client) netError(err error) error {
	if te := trustError(err); te != nil {
		return te
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return fmt.Errorf("no hubo respuesta de %s", c.server)
	}
	return fmt.Errorf("no se pudo conectar con %s: %w", c.server, err)
}

func apiError(resp *http.Response) error {
	e := &APIError{Status: resp.StatusCode}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var d proto.ErrorData
	if json.Unmarshal(b, &d) == nil {
		e.Code, e.Message = d.Code, d.Message
	}
	if e.Code == "" {
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			e.Code = proto.ErrAuth
		case http.StatusRequestEntityTooLarge:
			e.Code = proto.ErrTooLarge
		case http.StatusTooManyRequests:
			e.Code = proto.ErrRateLimit
		}
	}
	return e
}

func (c *Client) postJSON(ctx context.Context, path string, in, out any) error {
	return c.post(ctx, path, "", in, out)
}

// post sends a JSON request (no body when in is nil), with a bearer token
// when one is given, and decodes the reply into out unless out is nil.
func (c *Client) post(ctx context.Context, path, token string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url(path), body)
	if err != nil {
		return err
	}
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return c.netError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return apiError(resp)
	}
	if out == nil {
		io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// Check contacts the server only to validate its certificate. It returns
// *UnknownCertError or *CertMismatchError when trust fails.
func (c *Client) Check(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, c.url("/"), nil)
	if err != nil {
		return err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return c.netError(err)
	}
	resp.Body.Close()
	return nil
}

func (c *Client) keyPath(username string) string {
	safe := strings.NewReplacer(":", "_", "/", "_", "[", "", "]", "").Replace(c.server)
	return filepath.Join(c.dir, "keys", username+"@"+safe+".x25519")
}

// Register creates an account. It generates an X25519 key pair, sends the
// public half and stores the private half (0600) in the config dir; the
// session is saved on success.
func (c *Client) Register(ctx context.Context, username, password, invite string) (proto.AuthResp, error) {
	var resp proto.AuthResp
	key, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return resp, err
	}
	req := proto.RegisterReq{
		Username: username,
		Password: password,
		Invite:   strings.TrimSpace(invite),
		PubKey:   base64.StdEncoding.EncodeToString(key.PublicKey().Bytes()),
	}
	if err := c.postJSON(ctx, "/api/register", req, &resp); err != nil {
		return resp, err
	}
	priv := base64.StdEncoding.EncodeToString(key.Bytes()) + "\n"
	if err := writePrivate(c.keyPath(resp.User.Name), []byte(priv)); err != nil {
		return resp, fmt.Errorf("cuenta creada, pero no se pudo guardar la llave privada: %w", err)
	}
	return resp, c.adopt(resp)
}

// Login opens a session and saves it. After an admin reset the reply has
// MustChangePassword set (also kept in the saved session): the caller must
// get the password changed with ChangePassword before anything else.
func (c *Client) Login(ctx context.Context, username, password string) (proto.AuthResp, error) {
	var resp proto.AuthResp
	if err := c.postJSON(ctx, "/api/login", proto.LoginReq{Username: username, Password: password}, &resp); err != nil {
		return resp, err
	}
	return resp, c.adopt(resp)
}

func (c *Client) adopt(resp proto.AuthResp) error {
	c.mu.Lock()
	c.token, c.username = resp.Token, resp.User.Name
	c.mu.Unlock()
	sess := Session{Server: c.server, Username: resp.User.Name, Token: resp.Token, MustChange: resp.MustChangePassword}
	if err := SaveSession(c.dir, sess); err != nil {
		return fmt.Errorf("no se pudo guardar la sesión: %w", err)
	}
	return nil
}

// ChangePassword changes the user's password. The server revokes every other
// session and answers with a fresh token for this one: it replaces the old
// token in memory and in the saved session, and the connection loop uses it
// from its next (re)connection on.
func (c *Client) ChangePassword(ctx context.Context, old, new string) (proto.AuthResp, error) {
	var resp proto.AuthResp
	c.authMu.Lock()
	defer c.authMu.Unlock()
	c.mu.Lock()
	token, username := c.token, c.username
	c.mu.Unlock()
	if token == "" {
		return resp, &APIError{Status: http.StatusUnauthorized, Code: proto.ErrAuth, Message: "no hay una sesión abierta"}
	}
	if err := c.post(ctx, "/api/password", token, proto.PasswordReq{Old: old, New: new}, &resp); err != nil {
		return resp, err
	}
	if resp.Token == "" {
		return resp, errors.New("el servidor no devolvió una sesión nueva")
	}
	if resp.User.Name == "" {
		resp.User.Name = username
	}
	return resp, c.adopt(resp)
}

// Logout forgets the session locally (connection, token, saved session) and
// then asks the server to revoke it. The local part always happens, also
// when the server cannot be reached; an error revoking is not reported
// because there is nothing left to do about it.
func (c *Client) Logout(ctx context.Context) error {
	c.Close()
	c.mu.Lock()
	token := c.token
	c.token = ""
	c.mu.Unlock()
	err := DeleteSession(c.dir)
	if token != "" {
		c.post(ctx, "/api/logout", token, nil, nil)
	}
	return err
}

// Start opens the WebSocket and keeps it open, reconnecting with backoff.
// Every event is passed to handler from a single goroutine. The server sends
// a fresh proto.EvReady after each (re)connection. Start returns at once;
// calling it again restarts the loop.
func (c *Client) Start(handler func(Event)) {
	c.Close()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	c.mu.Lock()
	c.cancel, c.done = cancel, done
	c.mu.Unlock()
	go func() {
		defer close(done)
		c.run(ctx, handler)
	}()
}

// Close stops the connection loop. It does not wait for it; use Wait.
func (c *Client) Close() {
	c.mu.Lock()
	cancel, conn := c.cancel, c.conn
	c.cancel = nil
	c.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if conn != nil {
		conn.CloseNow()
	}
}

// Wait blocks until the loop started by the last Start has finished.
func (c *Client) Wait() {
	c.mu.Lock()
	done := c.done
	c.mu.Unlock()
	if done != nil {
		<-done
	}
}

func (c *Client) run(ctx context.Context, handler func(Event)) {
	for attempt := 0; ; attempt++ {
		handler(Event{Type: EvConnecting})
		// Wait for a token replacement in flight (see ChangePassword).
		c.authMu.RLock()
		token := c.Token()
		c.authMu.RUnlock()
		dctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		conn, resp, err := websocket.Dial(dctx, "wss://"+c.server+"/ws", &websocket.DialOptions{
			HTTPClient: c.http,
			HTTPHeader: http.Header{"Authorization": {"Bearer " + token}},
		})
		cancel()
		if err == nil {
			attempt = -1
			err = c.serve(ctx, conn, handler)
		} else {
			if resp != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden) {
				c.authMu.RLock()
				replaced := c.Token() != token
				c.authMu.RUnlock()
				if replaced && ctx.Err() == nil {
					// The token changed while dialing: try again with the new one.
					attempt = -1
					continue
				}
				if ctx.Err() == nil {
					handler(Event{Type: EvAuthFailed, Err: errors.New("la sesión ya no es válida; vuelve a entrar")})
				}
				return
			}
			err = c.netError(err)
		}
		if ctx.Err() != nil {
			return
		}
		handler(Event{Type: EvDisconnected, Err: err})
		select {
		case <-ctx.Done():
			return
		case <-time.After(c.backoff(max(attempt, 0))):
		}
	}
}

// serve reads frames until the connection fails.
func (c *Client) serve(ctx context.Context, conn *websocket.Conn, handler func(Event)) error {
	// A full history page of long messages is far above the 32 KiB default.
	conn.SetReadLimit(32 << 20)
	c.mu.Lock()
	c.conn = conn
	c.mu.Unlock()
	cctx, cancel := context.WithCancel(ctx)
	defer func() {
		cancel()
		c.mu.Lock()
		if c.conn == conn {
			c.conn = nil
		}
		c.mu.Unlock()
		conn.CloseNow()
	}()
	go keepAlive(cctx, conn)
	for {
		var env proto.Envelope
		if err := wsjson.Read(cctx, conn, &env); err != nil {
			return fmt.Errorf("se perdió la conexión: %w", err)
		}
		ev, err := decode(env)
		if err != nil {
			continue // unknown or malformed frame: ignore, stay connected
		}
		if r, ok := ev.Data.(proto.ReadyData); ok {
			c.maxFile.Store(r.MaxFileBytes)
		}
		handler(ev)
	}
}

// keepAlive pings so a dead link is noticed without waiting for a write.
func keepAlive(ctx context.Context, conn *websocket.Conn) {
	t := time.NewTicker(25 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			pctx, cancel := context.WithTimeout(ctx, 10*time.Second)
			err := conn.Ping(pctx)
			cancel()
			if err != nil {
				conn.CloseNow()
				return
			}
		}
	}
}

func unpack[T any](env proto.Envelope) (any, error) {
	var v T
	err := env.Unpack(&v)
	return v, err
}

func decode(env proto.Envelope) (Event, error) {
	ev := Event{Type: env.Type, Ref: env.Ref}
	var err error
	switch env.Type {
	case proto.EvReady:
		ev.Data, err = unpack[proto.ReadyData](env)
	case proto.EvOK:
	case proto.EvError:
		ev.Data, err = unpack[proto.ErrorData](env)
	case proto.EvMessage:
		ev.Data, err = unpack[proto.Message](env)
	case proto.EvHistory:
		ev.Data, err = unpack[proto.HistoryData](env)
	case proto.EvChannels:
		ev.Data, err = unpack[proto.ChannelsData](env)
	case proto.EvConv:
		ev.Data, err = unpack[proto.Conversation](env)
	case proto.EvConvGone:
		ev.Data, err = unpack[proto.ConvRef](env)
	case proto.EvMembers:
		ev.Data, err = unpack[proto.MembersData](env)
	case proto.EvPresence:
		ev.Data, err = unpack[proto.PresenceData](env)
	case proto.EvUser:
		ev.Data, err = unpack[proto.User](env)
	case proto.EvTyping:
		ev.Data, err = unpack[proto.TypingData](env)
	case proto.EvDeleted:
		ev.Data, err = unpack[proto.DeletedData](env)
	case proto.EvInviteCode:
		ev.Data, err = unpack[proto.InviteCodeData](env)
	case proto.EvSessions:
		ev.Data, err = unpack[proto.SessionsData](env)
	case proto.EvTempPassword:
		ev.Data, err = unpack[proto.TempPasswordData](env)
	case proto.EvEdited:
		ev.Data, err = unpack[proto.Message](env)
	case proto.EvRead:
		ev.Data, err = unpack[proto.ReadEvent](env)
	case proto.EvSearch:
		ev.Data, err = unpack[proto.SearchData](env)
	default:
		err = fmt.Errorf("unknown event %q", env.Type)
	}
	return ev, err
}

// send writes one command frame and returns the Ref the reply will echo.
func (c *Client) send(typ string, data any) (string, error) {
	c.mu.Lock()
	conn := c.conn
	c.mu.Unlock()
	if conn == nil {
		return "", ErrNotConnected
	}
	ref := "c" + strconv.FormatUint(c.refN.Add(1), 10)
	env, err := proto.Pack(typ, ref, data)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := wsjson.Write(ctx, conn, env); err != nil {
		return "", ErrNotConnected
	}
	return ref, nil
}

// Typed helpers, one per proto.Cmd*. Each returns the Ref of the request.

// Send posts text into conv. replyTo is the ID of the message of the same
// conversation being answered, or 0.
func (c *Client) Send(conv int64, text string, replyTo int64) (string, error) {
	return c.send(proto.CmdSend, proto.SendData{Conv: conv, Text: text, ReplyTo: replyTo})
}

// Edit replaces the text of one of the user's own text messages (reply:
// proto.EvEdited, also sent to every member).
func (c *Client) Edit(msg int64, text string) (string, error) {
	return c.send(proto.CmdEdit, proto.EditData{Msg: msg, Text: text})
}

// Search looks for messages containing query (reply: proto.EvSearch). conv 0
// searches every conversation of the user; before continues an earlier
// search from SearchData.Next.
func (c *Client) Search(query string, conv, before int64, limit int) (string, error) {
	return c.send(proto.CmdSearch, proto.SearchReq{Query: query, Conv: conv, Before: before, Limit: limit})
}

// Mute turns the user's own mute setting of a conversation on or off (reply:
// proto.EvConv, also sent to the user's other sessions).
func (c *Client) Mute(conv int64, on bool) (string, error) {
	return c.send(proto.CmdMute, proto.MuteData{Conv: conv, On: on})
}

func (c *Client) History(conv, before int64, limit int) (string, error) {
	return c.send(proto.CmdHistory, proto.HistoryReq{Conv: conv, Before: before, Limit: limit})
}

func (c *Client) Channels() (string, error) { return c.send(proto.CmdChannels, nil) }

func (c *Client) Create(kind, name string, members []int64) (string, error) {
	return c.send(proto.CmdCreate, proto.CreateData{Kind: kind, Name: name, Members: members})
}

func (c *Client) Join(conv int64) (string, error) {
	return c.send(proto.CmdJoin, proto.ConvRef{Conv: conv})
}

func (c *Client) Leave(conv int64) (string, error) {
	return c.send(proto.CmdLeave, proto.ConvRef{Conv: conv})
}

func (c *Client) DM(user int64) (string, error) {
	return c.send(proto.CmdDM, proto.UserRef{User: user})
}

func (c *Client) Invite(conv, user int64) (string, error) {
	return c.send(proto.CmdInvite, proto.InviteData{Conv: conv, User: user})
}

func (c *Client) Members(conv int64) (string, error) {
	return c.send(proto.CmdMembers, proto.ConvRef{Conv: conv})
}

func (c *Client) Typing(conv int64) (string, error) {
	return c.send(proto.CmdTyping, proto.ConvRef{Conv: conv})
}

func (c *Client) Read(conv, msg int64) (string, error) {
	return c.send(proto.CmdRead, proto.ReadData{Conv: conv, Msg: msg})
}

func (c *Client) Delete(msg int64) (string, error) {
	return c.send(proto.CmdDelete, proto.MsgRef{Msg: msg})
}

func (c *Client) MkInvite() (string, error) { return c.send(proto.CmdMkInvite, nil) }

// Sessions asks for the user's open sessions (reply: proto.EvSessions).
func (c *Client) Sessions() (string, error) { return c.send(proto.CmdSessions, nil) }

// Revoke closes one of the user's sessions; 0 closes every session except
// the current one (reply: proto.EvSessions with the updated list).
func (c *Client) Revoke(session int64) (string, error) {
	return c.send(proto.CmdRevoke, proto.RevokeData{Session: session})
}

// Server administration (server admins only).

func (c *Client) SetAdmin(user int64, on bool) (string, error) {
	return c.send(proto.CmdSetAdmin, proto.SetFlagData{User: user, On: on})
}

func (c *Client) SetDisabled(user int64, on bool) (string, error) {
	return c.send(proto.CmdSetDisabled, proto.SetFlagData{User: user, On: on})
}

// ResetPassword replaces a user's password with a temporary one (reply:
// proto.EvTempPassword).
func (c *Client) ResetPassword(user int64) (string, error) {
	return c.send(proto.CmdResetPassword, proto.UserRef{User: user})
}

// Group administration (group admins only).

func (c *Client) Rename(conv int64, name string) (string, error) {
	return c.send(proto.CmdRename, proto.RenameData{Conv: conv, Name: name})
}

func (c *Client) Kick(conv, user int64) (string, error) {
	return c.send(proto.CmdKick, proto.InviteData{Conv: conv, User: user})
}

func (c *Client) SetGroupAdmin(conv, user int64, on bool) (string, error) {
	return c.send(proto.CmdSetGroupAdmin, proto.GroupAdminData{Conv: conv, User: user, On: on})
}
