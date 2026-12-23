package client

import (
	"bufio"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
)

// UnknownCertError means the server's certificate does not verify against
// the system roots and has not been pinned yet. The caller should show the
// fingerprint, ask the user, and call Client.Trust to pin it.
type UnknownCertError struct {
	Server      string
	Fingerprint string // lowercase hex SHA-256 of the leaf certificate DER
}

func (e *UnknownCertError) Error() string {
	return fmt.Sprintf("el certificado de %s no es de confianza todavía (huella %s)", e.Server, e.Fingerprint)
}

// CertMismatchError means a pinned server presented a different certificate.
type CertMismatchError struct {
	Server   string
	Pinned   string
	Got      string
	PinsFile string
}

func (e *CertMismatchError) Error() string {
	return fmt.Sprintf("el certificado de %s cambió: se esperaba la huella %s y llegó %s. "+
		"Puede ser un ataque. Si el cambio es legítimo, borra su línea en %s",
		e.Server, short(e.Pinned), short(e.Got), e.PinsFile)
}

func short(fp string) string {
	if len(fp) > 16 {
		return fp[:16] + "…"
	}
	return fp
}

// Fingerprint returns the lowercase hex SHA-256 of a certificate's DER bytes.
func Fingerprint(der []byte) string {
	sum := sha256.Sum256(der)
	return hex.EncodeToString(sum[:])
}

// FormatFingerprint groups a fingerprint in blocks of four for display.
func FormatFingerprint(fp string) string {
	var b strings.Builder
	for i := 0; i < len(fp); i += 4 {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(fp[i:min(i+4, len(fp))])
	}
	return b.String()
}

func pinsPath(dir string) string { return filepath.Join(dir, "known_servers") }

// readPins loads the "host:port fingerprint" lines of known_servers.
func readPins(dir string) (map[string]string, error) {
	pins := map[string]string{}
	f, err := os.Open(pinsPath(dir))
	if errors.Is(err, os.ErrNotExist) {
		return pins, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) != 2 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		pins[fields[0]] = strings.ToLower(fields[1])
	}
	return pins, sc.Err()
}

// Trust pins fingerprint for this client's server. It refuses to replace an
// existing, different pin.
func (c *Client) Trust(fingerprint string) error {
	c.pinMu.Lock()
	defer c.pinMu.Unlock()
	fingerprint = strings.ToLower(strings.TrimSpace(fingerprint))
	if len(fingerprint) != sha256.Size*2 {
		return errors.New("huella inválida")
	}
	pins, err := readPins(c.dir)
	if err != nil {
		return err
	}
	if old, ok := pins[c.server]; ok {
		if old == fingerprint {
			return nil
		}
		return &CertMismatchError{Server: c.server, Pinned: old, Got: fingerprint, PinsFile: pinsPath(c.dir)}
	}
	pins[c.server] = fingerprint
	var b strings.Builder
	for srv, fp := range pins {
		fmt.Fprintf(&b, "%s %s\n", srv, fp)
	}
	return writePrivate(pinsPath(c.dir), []byte(b.String()))
}

// verifyConnection implements the trust policy: a certificate that verifies
// normally is accepted; otherwise it must match the pin for this server.
func (c *Client) verifyConnection(cs tls.ConnectionState) error {
	if len(cs.PeerCertificates) == 0 {
		return errors.New("el servidor no presentó certificado")
	}
	leaf := cs.PeerCertificates[0]
	host, _, err := net.SplitHostPort(c.server)
	if err != nil {
		host = c.server
	}
	inter := x509.NewCertPool()
	for _, cert := range cs.PeerCertificates[1:] {
		inter.AddCert(cert)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: host, Roots: c.roots, Intermediates: inter}); err == nil {
		return nil
	}
	got := Fingerprint(leaf.Raw)
	c.pinMu.Lock()
	pins, err := readPins(c.dir)
	c.pinMu.Unlock()
	if err != nil {
		return fmt.Errorf("no se pudo leer %s: %w", pinsPath(c.dir), err)
	}
	pinned, ok := pins[c.server]
	switch {
	case !ok:
		return &UnknownCertError{Server: c.server, Fingerprint: got}
	case pinned != got:
		return &CertMismatchError{Server: c.server, Pinned: pinned, Got: got, PinsFile: pinsPath(c.dir)}
	}
	return nil
}
