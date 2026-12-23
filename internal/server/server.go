// Package server implements termchat-server: accounts, conversations,
// encrypted storage, file transfer and the WebSocket fan-out described in
// internal/proto.
package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Config configures a Server.
type Config struct {
	// DataDir holds termchat.db and files/. Created if missing.
	DataDir string
	// MasterKey is the 32-byte key for encryption at rest.
	MasterKey []byte
	// OpenRegistration lets anyone register without an invite code.
	OpenRegistration bool
	// MaxFileBytes is the upload limit. 0 means 25 MiB.
	MaxFileBytes int64
	// AuthPerMinute limits login/register attempts per client IP.
	// 0 means the default (20); a negative value disables the limit.
	AuthPerMinute int
	// Argon overrides the argon2id parameters (tests use cheap ones).
	Argon *ArgonParams
	// Logger receives operational logs. nil discards them.
	Logger *log.Logger
}

const (
	defaultMaxFileBytes = 25 << 20
	defaultAuthPerMin   = 20
	maxJSONBody         = 64 << 10
	wsReadLimit         = 128 << 10
	wsQueueLen          = 256
	wsWriteTimeout      = 10 * time.Second
	wsPingInterval      = 30 * time.Second
	jsonReadTimeout     = 15 * time.Second
	uploadReadTimeout   = 5 * time.Minute
	maxParallelUploads  = 4
	maxParallelHashes   = 4
)

// Server is the termchat server state. Create it with New, serve
// Handler(), and Close it when done.
type Server struct {
	cfg      Config
	log      *log.Logger
	db       *sql.DB
	seal     *sealer
	argon    ArgonParams
	filesDir string
	maxFile  int64
	limiter  *rateLimiter

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	hashSem   chan struct{}
	uploadSem chan struct{}

	// mu serializes every state change together with its fan-out, so
	// events reach clients in the order the changes were stored.
	mu     sync.Mutex
	conns  map[int64]map[*conn]struct{}
	closed bool
}

// New opens (or creates) the data directory and database.
func New(cfg Config) (*Server, error) {
	if cfg.DataDir == "" {
		return nil, errors.New("falta el directorio de datos")
	}
	seal, err := newSealer(cfg.MasterKey)
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg:       cfg,
		log:       cfg.Logger,
		seal:      seal,
		argon:     DefaultArgon,
		filesDir:  filepath.Join(cfg.DataDir, "files"),
		maxFile:   cfg.MaxFileBytes,
		hashSem:   make(chan struct{}, maxParallelHashes),
		uploadSem: make(chan struct{}, maxParallelUploads),
		conns:     make(map[int64]map[*conn]struct{}),
	}
	if s.log == nil {
		s.log = log.New(io.Discard, "", 0)
	}
	if cfg.Argon != nil {
		s.argon = *cfg.Argon
	}
	if s.maxFile <= 0 {
		s.maxFile = defaultMaxFileBytes
	}
	switch {
	case cfg.AuthPerMinute == 0:
		s.limiter = newRateLimiter(defaultAuthPerMin)
	case cfg.AuthPerMinute > 0:
		s.limiter = newRateLimiter(cfg.AuthPerMinute)
	}
	if err := os.MkdirAll(s.filesDir, 0o700); err != nil {
		return nil, err
	}
	if s.db, err = openDB(filepath.Join(cfg.DataDir, "termchat.db")); err != nil {
		return nil, fmt.Errorf("abriendo la base de datos: %w", err)
	}
	if err := s.initStore(); err != nil {
		s.db.Close()
		return nil, err
	}
	s.ctx, s.cancel = context.WithCancel(context.Background())
	return s, nil
}

// Handler returns the HTTP handler for the API and the WebSocket endpoint.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/register", s.method(http.MethodPost, s.handleRegister))
	mux.HandleFunc("/api/login", s.method(http.MethodPost, s.handleLogin))
	mux.HandleFunc("/api/files", s.method(http.MethodPost, s.handleUpload))
	mux.HandleFunc("/api/files/{id}", s.method(http.MethodGet, s.handleDownload))
	mux.HandleFunc("/ws", s.method(http.MethodGet, s.handleWS))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		writeErr(w, errNotFound("Ruta desconocida."))
	})
	return mux
}

// Close disconnects every WebSocket client and closes the database.
func (s *Server) Close() error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil
	}
	s.closed = true
	s.mu.Unlock()
	s.cancel()
	s.wg.Wait()
	return s.db.Close()
}
