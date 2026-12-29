// Package client is the termchat connection layer: HTTPS + WebSocket against
// the contract in internal/proto, TLS trust-on-first-use, the saved session
// and file transfer. It has no UI.
package client

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

// EnvConfigDir overrides the configuration directory (useful to run two
// clients on one machine).
const EnvConfigDir = "TERMCHAT_CONFIG_DIR"

// DefaultServer is used when no server is given.
const DefaultServer = "localhost:8443"

// ConfigDir returns the directory holding the session, pinned certificates
// and keys: $TERMCHAT_CONFIG_DIR or ~/.config/termchat.
func ConfigDir() string {
	if d := os.Getenv(EnvConfigDir); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(".", ".termchat")
	}
	return filepath.Join(home, ".config", "termchat")
}

// NormalizeServer turns user input into "host:port".
func NormalizeServer(s string) string {
	s = strings.TrimSpace(s)
	for _, p := range []string{"https://", "wss://", "http://", "ws://"} {
		s = strings.TrimPrefix(s, p)
	}
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return DefaultServer
	}
	// Add the default port when none is present (also for bracketed IPv6).
	if !strings.Contains(s, ":") || strings.HasSuffix(s, "]") {
		s += ":8443"
	}
	return s
}

// Session is what is kept between launches so login can be skipped.
type Session struct {
	Server   string `json:"server"`
	Username string `json:"username"`
	Token    string `json:"token"`
	// MustChange records AuthResp.MustChangePassword until the password is
	// changed, so quitting in between does not skip the forced change.
	MustChange bool `json:"must_change,omitempty"`
}

func sessionPath(dir string) string { return filepath.Join(dir, "session.json") }

// LoadSession reads the saved session from dir. It returns (nil, nil) when
// there is none.
func LoadSession(dir string) (*Session, error) {
	b, err := os.ReadFile(sessionPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var s Session
	if err := json.Unmarshal(b, &s); err != nil {
		return nil, err
	}
	if s.Token == "" || s.Server == "" {
		return nil, nil
	}
	return &s, nil
}

// SaveSession writes the session to dir with 0600 permissions.
func SaveSession(dir string, s Session) error {
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return err
	}
	return writePrivate(sessionPath(dir), b)
}

// DeleteSession removes the saved session, if any.
func DeleteSession(dir string) error {
	err := os.Remove(sessionPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

// writePrivate writes a file readable only by the owner, creating the
// directory (0700) when needed. The write is atomic.
func writePrivate(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(path), ".tmp-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	if err := tmp.Chmod(0o600); err == nil {
		_, err = tmp.Write(data)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(name, path)
	}
	if err != nil {
		os.Remove(name)
	}
	return err
}

// ExpandPath cleans a path typed or pasted by the user: surrounding quotes,
// shell-escaped spaces and a leading ~ are resolved.
func ExpandPath(p string) string {
	p = strings.TrimSpace(p)
	if len(p) >= 2 && (p[0] == '"' || p[0] == '\'') && p[len(p)-1] == p[0] {
		p = p[1 : len(p)-1]
	} else {
		p = strings.ReplaceAll(p, `\ `, " ")
	}
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			p = filepath.Join(home, p[1:])
		}
	}
	return p
}
