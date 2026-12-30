package client

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/eddyv73/termchat/internal/proto"
)

// DefaultDownloadDir is ~/Downloads/termchat.
func DefaultDownloadDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return "termchat-descargas"
	}
	return filepath.Join(home, "Downloads", "termchat")
}

// HumanSize formats a byte count ("220 KB", "1.4 MB").
func HumanSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	units := []string{"KB", "MB", "GB", "TB"}
	v := float64(n) / unit
	i := 0
	for v >= unit && i < len(units)-1 {
		v /= unit
		i++
	}
	if v >= 10 || v == float64(int64(v)) {
		return fmt.Sprintf("%.0f %s", v, units[i])
	}
	return fmt.Sprintf("%.1f %s", v, units[i])
}

// UploadFile sends the file at path into conversation conv. The server posts
// the resulting message to the members; it is also returned. Files above the
// limit announced by the server are refused before sending anything. replyTo
// is the ID of the message being answered, or 0.
func (c *Client) UploadFile(ctx context.Context, conv int64, path string, replyTo int64) (proto.Message, error) {
	var msg proto.Message
	path = ExpandPath(path)
	f, err := os.Open(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return msg, fmt.Errorf("no existe el archivo %s", path)
		}
		return msg, fmt.Errorf("no se pudo abrir el archivo: %w", err)
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return msg, err
	}
	if st.IsDir() {
		return msg, fmt.Errorf("%s es una carpeta, no un archivo", path)
	}
	if limit := c.MaxFileBytes(); limit > 0 && st.Size() > limit {
		return msg, &APIError{Code: proto.ErrTooLarge, Message: fmt.Sprintf(
			"el archivo pesa %s; el límite del servidor es %s", HumanSize(st.Size()), HumanSize(limit))}
	}
	q := url.Values{"conv": {strconv.FormatInt(conv, 10)}, "name": {filepath.Base(path)}}
	if replyTo != 0 {
		q.Set("reply_to", strconv.FormatInt(replyTo, 10))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.url("/api/files?"+q.Encode()), f)
	if err != nil {
		return msg, err
	}
	req.ContentLength = st.Size()
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Authorization", "Bearer "+c.Token())
	resp, err := c.http.Do(req)
	if err != nil {
		return msg, c.netError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return msg, apiError(resp)
	}
	return msg, json.NewDecoder(resp.Body).Decode(&msg)
}

// DownloadFile fetches a file into destDir (DefaultDownloadDir when empty)
// and returns the path written. The name comes from the server's
// Content-Disposition. Existing files are never overwritten: " (1)", " (2)"…
// is added before the extension.
func (c *Client) DownloadFile(ctx context.Context, fileID int64, destDir string) (string, error) {
	if destDir == "" {
		destDir = DefaultDownloadDir()
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url("/api/files/"+strconv.FormatInt(fileID, 10)), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token())
	resp, err := c.http.Do(req)
	if err != nil {
		return "", c.netError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return "", apiError(resp)
	}
	name := safeName(dispositionName(resp.Header.Get("Content-Disposition")))
	if name == "" {
		name = "archivo-" + strconv.FormatInt(fileID, 10)
	}
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return "", err
	}
	f, err := createUnique(destDir, name)
	if err != nil {
		return "", err
	}
	_, err = io.Copy(f, resp.Body)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(f.Name())
		return "", fmt.Errorf("la descarga se interrumpió: %w", err)
	}
	return f.Name(), nil
}

// FetchFile returns a file's bytes in memory (for previews). It uses the
// same authenticated endpoint as DownloadFile, so only members of the
// file's conversation get it. Files larger than the server's announced
// limit (or 64 MiB when unknown) are refused.
func (c *Client) FetchFile(ctx context.Context, fileID int64) ([]byte, error) {
	limit := c.MaxFileBytes()
	if limit <= 0 {
		limit = 64 << 20
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url("/api/files/"+strconv.FormatInt(fileID, 10)), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token())
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, c.netError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return nil, apiError(resp)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, fmt.Errorf("la descarga se interrumpió: %w", err)
	}
	if int64(len(data)) > limit {
		return nil, &APIError{Code: proto.ErrTooLarge, Message: "el archivo es más grande que el límite del servidor"}
	}
	return data, nil
}

func dispositionName(h string) string {
	if h == "" {
		return ""
	}
	_, params, err := mime.ParseMediaType(h)
	if err != nil {
		return ""
	}
	return params["filename"]
}

// safeName keeps only the last path element of a server-provided name so a
// hostile name cannot escape the download directory.
func safeName(name string) string {
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(filepath.Clean("/" + name))
	name = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f {
			return -1
		}
		return r
	}, name)
	if name == "/" || name == "." || name == ".." {
		return ""
	}
	return name
}

// createUnique creates dir/name exclusively, trying "name (1).ext",
// "name (2).ext"… while the name is taken.
func createUnique(dir, name string) (*os.File, error) {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for i := 0; i < 10000; i++ {
		candidate := name
		if i > 0 {
			candidate = fmt.Sprintf("%s (%d)%s", base, i, ext)
		}
		f, err := os.OpenFile(filepath.Join(dir, candidate), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, os.ErrExist) {
			return nil, err
		}
	}
	return nil, errors.New("no se encontró un nombre libre para el archivo")
}
