package server

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"termchat/internal/proto"
)

var (
	userNameRe = regexp.MustCompile(`^[a-z0-9_-]{2,24}$`)
	convNameRe = regexp.MustCompile(`^[a-z0-9_-]{2,32}$`)
)

const (
	minPasswordChars = 8
	maxPasswordBytes = 512
	maxFileNameBytes = 255
)

func (s *Server) method(m string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != m {
			w.Header().Set("Allow", m)
			writeErr(w, &apiErr{Code: proto.ErrBadRequest, Msg: "Método no permitido.", Status: http.StatusMethodNotAllowed})
			return
		}
		h(w, r)
	}
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// allowAuth applies the per-IP limit on login/register attempts.
func (s *Server) allowAuth(w http.ResponseWriter, r *http.Request) bool {
	if s.limiter == nil || s.limiter.allow(clientIP(r)) {
		return true
	}
	w.Header().Set("Retry-After", "60")
	writeErr(w, &apiErr{Code: proto.ErrForbidden, Msg: "Demasiados intentos. Espera un minuto.", Status: http.StatusTooManyRequests})
	return false
}

func (s *Server) readJSON(w http.ResponseWriter, r *http.Request, v any) *apiErr {
	http.NewResponseController(w).SetReadDeadline(time.Now().Add(jsonReadTimeout))
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxJSONBody))
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			return errTooLarge("La petición es demasiado grande.")
		}
		return errBadRequest("No se pudo leer la petición.")
	}
	if err := json.Unmarshal(body, v); err != nil {
		return errBadRequest("JSON inválido.")
	}
	return nil
}

// authUser resolves the bearer token of a request.
func (s *Server) authUser(r *http.Request) (proto.User, *apiErr) {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return proto.User{}, errAuth("Falta el token de sesión.")
	}
	u, ok, err := s.userByToken(strings.TrimSpace(h[len(prefix):]))
	if err != nil {
		return u, s.toAPIErr(err)
	}
	if !ok {
		return u, errAuth("Sesión inválida. Inicia sesión de nuevo.")
	}
	return u, nil
}

// hash runs argon2id with bounded parallelism (each run uses real memory).
func (s *Server) hash(r *http.Request, password string) (string, error) {
	select {
	case s.hashSem <- struct{}{}:
		defer func() { <-s.hashSem }()
	case <-r.Context().Done():
		return "", r.Context().Err()
	}
	return hashPassword(s.argon, password)
}

func (s *Server) handleRegister(w http.ResponseWriter, r *http.Request) {
	if !s.allowAuth(w, r) {
		return
	}
	var req proto.RegisterReq
	if e := s.readJSON(w, r, &req); e != nil {
		writeErr(w, e)
		return
	}
	name := strings.ToLower(strings.TrimSpace(req.Username))
	if !userNameRe.MatchString(name) {
		writeErr(w, errBadRequest("El usuario debe tener de 2 a 24 caracteres: a-z, 0-9, _ o -."))
		return
	}
	if utf8.RuneCountInString(req.Password) < minPasswordChars {
		writeErr(w, errBadRequest("La contraseña debe tener al menos 8 caracteres."))
		return
	}
	if len(req.Password) > maxPasswordBytes {
		writeErr(w, errBadRequest("La contraseña es demasiado larga."))
		return
	}
	if len(req.PubKey) > 256 {
		writeErr(w, errBadRequest("La llave pública es demasiado larga."))
		return
	}
	// Cheap checks first, so a request that cannot succeed does not cost
	// an argon2 run. They are repeated atomically in createUser.
	s.mu.Lock()
	err := s.checkRegistration(s.db, name, req.Invite)
	s.mu.Unlock()
	if err != nil {
		writeErr(w, s.toAPIErr(err))
		return
	}
	pass, err := s.hash(r, req.Password)
	if err != nil {
		writeErr(w, s.toAPIErr(err))
		return
	}
	s.mu.Lock()
	resp, err := s.createUser(name, pass, req.Invite, req.PubKey)
	s.mu.Unlock()
	if err != nil {
		writeErr(w, s.toAPIErr(err))
		return
	}
	writeJSON(w, http.StatusOK, resp)
}

type rowQuerier interface {
	QueryRow(query string, args ...any) *sql.Row
}

// checkRegistration validates name availability and the invite rule.
// It returns first=true when this would be the first user.
func (s *Server) checkRegistration(q rowQuerier, name, invite string) error {
	_, err := s.registrationState(q, name, invite)
	return err
}

func (s *Server) registrationState(q rowQuerier, name, invite string) (first bool, err error) {
	var users, taken int
	if err := q.QueryRow(`SELECT COUNT(*), COALESCE(SUM(name = ?), 0) FROM users`, name).Scan(&users, &taken); err != nil {
		return false, err
	}
	first = users == 0
	if !first && !s.cfg.OpenRegistration {
		if strings.TrimSpace(invite) == "" {
			return false, errInvite("El registro requiere un código de invitación.")
		}
		var free int
		if err := q.QueryRow(`SELECT COUNT(*) FROM invites WHERE code_hash = ? AND used_by IS NULL`,
			hashInvite(invite)).Scan(&free); err != nil {
			return false, err
		}
		if free == 0 {
			return false, errInvite("El código de invitación no es válido o ya se usó.")
		}
	}
	if taken > 0 {
		return false, errConflict("Ese nombre de usuario ya existe.")
	}
	return first, nil
}

// createUser inserts the user, consumes the invite, joins #general, opens a
// session and announces the newcomer. Caller holds s.mu.
func (s *Server) createUser(name, pass, invite, pubkey string) (proto.AuthResp, error) {
	var resp proto.AuthResp
	tx, err := s.db.Begin()
	if err != nil {
		return resp, err
	}
	defer tx.Rollback()
	first, err := s.registrationState(tx, name, invite)
	if err != nil {
		return resp, err
	}
	now := nowMillis()
	res, err := tx.Exec(`INSERT INTO users(name, pass, admin, pubkey, created) VALUES(?, ?, ?, ?, ?)`,
		name, pass, first, pubkey, now)
	if err != nil {
		if isUniqueErr(err) {
			return resp, errConflict("Ese nombre de usuario ya existe.")
		}
		return resp, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return resp, err
	}
	if !first && !s.cfg.OpenRegistration {
		res, err := tx.Exec(`UPDATE invites SET used_by = ?, used_at = ? WHERE code_hash = ? AND used_by IS NULL`,
			id, now, hashInvite(invite))
		if err != nil {
			return resp, err
		}
		if n, _ := res.RowsAffected(); n != 1 {
			return resp, errInvite("El código de invitación no es válido o ya se usó.")
		}
	}
	var general int64
	if err := tx.QueryRow(`SELECT id FROM convs WHERE kind = 'channel' AND name = ?`, proto.GeneralChannel).Scan(&general); err != nil {
		return resp, err
	}
	if err := s.addMember(tx, general, id); err != nil {
		return resp, err
	}
	token, th, err := newToken()
	if err != nil {
		return resp, err
	}
	if _, err := tx.Exec(`INSERT INTO sessions(token_hash, user_id, created) VALUES(?, ?, ?)`, th, id, now); err != nil {
		return resp, err
	}
	if err := tx.Commit(); err != nil {
		return resp, err
	}
	resp = proto.AuthResp{Token: token, User: proto.User{ID: id, Name: name, Admin: first}}
	s.log.Printf("usuario registrado: %s (id %d, admin=%v)", name, id, first)
	s.broadcast(pack(proto.EvUser, "", resp.User))
	s.notifyConv(general, nil, "")
	return resp, nil
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !s.allowAuth(w, r) {
		return
	}
	var req proto.LoginReq
	if e := s.readJSON(w, r, &req); e != nil {
		writeErr(w, e)
		return
	}
	bad := errAuth("Usuario o contraseña incorrectos.")
	if len(req.Password) > maxPasswordBytes {
		writeErr(w, bad)
		return
	}
	name := strings.ToLower(strings.TrimSpace(req.Username))
	var u proto.User
	var pass string
	err := s.db.QueryRow(`SELECT id, name, admin, pass FROM users WHERE name = ?`, name).Scan(&u.ID, &u.Name, &u.Admin, &pass)
	found := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		writeErr(w, s.toAPIErr(err))
		return
	}
	select {
	case s.hashSem <- struct{}{}:
	case <-r.Context().Done():
		return
	}
	ok := false
	if found {
		ok = verifyPassword(pass, req.Password)
	} else {
		// Spend the same work for unknown users so timing does not
		// reveal which names exist.
		hashPassword(s.argon, req.Password)
	}
	<-s.hashSem
	if !ok {
		writeErr(w, bad)
		return
	}
	token, th, err := newToken()
	if err != nil {
		writeErr(w, s.toAPIErr(err))
		return
	}
	if _, err := s.db.Exec(`INSERT INTO sessions(token_hash, user_id, created) VALUES(?, ?, ?)`, th, u.ID, nowMillis()); err != nil {
		writeErr(w, s.toAPIErr(err))
		return
	}
	writeJSON(w, http.StatusOK, proto.AuthResp{Token: token, User: u})
}

// cleanFileName reduces a client-supplied name to a safe base name.
func cleanFileName(name string) (string, bool) {
	if !utf8.ValidString(name) {
		return "", false
	}
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	name = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return -1
		}
		return r
	}, name)
	name = strings.TrimSpace(name)
	if name == "" || name == "." || name == ".." || len(name) > maxFileNameBytes {
		return "", false
	}
	return name, true
}

func (s *Server) handleUpload(w http.ResponseWriter, r *http.Request) {
	u, e := s.authUser(r)
	if e != nil {
		writeErr(w, e)
		return
	}
	convID, err := strconv.ParseInt(r.URL.Query().Get("conv"), 10, 64)
	if err != nil {
		writeErr(w, errBadRequest("Falta la conversación (conv)."))
		return
	}
	name, ok := cleanFileName(r.URL.Query().Get("name"))
	if !ok {
		writeErr(w, errBadRequest("Nombre de archivo inválido."))
		return
	}
	tooLarge := errTooLarge("El archivo supera el límite de " + humanSize(s.maxFile) + ".")
	if r.ContentLength > s.maxFile {
		writeErr(w, tooLarge)
		return
	}
	s.mu.Lock()
	_, err = s.requireMember(convID, u.ID)
	s.mu.Unlock()
	if err != nil {
		writeErr(w, s.toAPIErr(err))
		return
	}
	// Uploads are buffered in memory; bound how many run at once.
	select {
	case s.uploadSem <- struct{}{}:
		defer func() { <-s.uploadSem }()
	case <-r.Context().Done():
		return
	}
	http.NewResponseController(w).SetReadDeadline(time.Now().Add(uploadReadTimeout))
	var buf bytes.Buffer
	if r.ContentLength > 0 {
		buf.Grow(int(r.ContentLength))
	}
	if _, err := buf.ReadFrom(http.MaxBytesReader(w, r.Body, s.maxFile)); err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			writeErr(w, tooLarge)
		} else {
			writeErr(w, errBadRequest("No se pudo leer el archivo."))
		}
		return
	}
	msg, err := s.storeFile(u, convID, name, buf.Bytes())
	if err != nil {
		writeErr(w, s.toAPIErr(err))
		return
	}
	writeJSON(w, http.StatusOK, msg)
}

// storeFile seals data to disk and posts the message that carries it.
func (s *Server) storeFile(u proto.User, convID int64, name string, data []byte) (proto.Message, error) {
	var msg proto.Message
	// 1. Reserve the file ID: it is the associated data of both seals.
	res, err := s.db.Exec(`INSERT INTO files(conv_id, uploader, size, name, created) VALUES(?, ?, ?, x'', ?)`,
		convID, u.ID, len(data), nowMillis())
	if err != nil {
		return msg, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return msg, err
	}
	path := s.filePath(id)
	done := false
	defer func() {
		if !done {
			os.Remove(path)
			os.Remove(path + ".tmp")
			s.db.Exec(`DELETE FROM files WHERE id = ?`, id)
		}
	}()
	// 2. Seal outside the lock; this is the slow part.
	sealedName, err := s.seal.seal(fnameAD(id), []byte(name))
	if err != nil {
		return msg, err
	}
	sealed, err := s.seal.seal(fileAD(id), data)
	if err != nil {
		return msg, err
	}
	if err := os.WriteFile(path+".tmp", sealed, 0o600); err != nil {
		return msg, err
	}
	if err := os.Rename(path+".tmp", path); err != nil {
		return msg, err
	}
	// 3. Post the message, re-checking membership: the user may have left
	// while the upload was in flight.
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.requireMember(convID, u.ID); err != nil {
		return msg, err
	}
	if _, err := s.db.Exec(`UPDATE files SET name = ? WHERE id = ?`, sealedName, id); err != nil {
		return msg, err
	}
	msg, err = s.insertMessage(convID, u, "", &proto.File{ID: id, Name: name, Size: int64(len(data))})
	if err != nil {
		return msg, err
	}
	done = true
	s.toMembers(convID, proto.EvMessage, msg, nil, "")
	return msg, nil
}

func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	u, e := s.authUser(r)
	if e != nil {
		writeErr(w, e)
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, errBadRequest("Identificador de archivo inválido."))
		return
	}
	notFound := errNotFound("El archivo no existe.")
	var convID int64
	var sealedName []byte
	// Only files whose message exists are visible; a pending upload is not.
	err = s.db.QueryRow(`SELECT f.conv_id, f.name FROM files f JOIN messages g ON g.file_id = f.id WHERE f.id = ?`, id).
		Scan(&convID, &sealedName)
	if errors.Is(err, sql.ErrNoRows) {
		writeErr(w, notFound)
		return
	}
	if err != nil {
		writeErr(w, s.toAPIErr(err))
		return
	}
	member, err := s.isMember(convID, u.ID)
	if err != nil {
		writeErr(w, s.toAPIErr(err))
		return
	}
	if !member {
		writeErr(w, errForbidden("No eres miembro de esta conversación."))
		return
	}
	name, err := s.seal.open(fnameAD(id), sealedName)
	if err != nil {
		writeErr(w, s.toAPIErr(err))
		return
	}
	sealed, err := os.ReadFile(s.filePath(id))
	if errors.Is(err, os.ErrNotExist) {
		writeErr(w, notFound)
		return
	}
	if err != nil {
		writeErr(w, s.toAPIErr(err))
		return
	}
	data, err := s.seal.open(fileAD(id), sealed)
	if err != nil {
		writeErr(w, s.toAPIErr(err))
		return
	}
	h := w.Header()
	h.Set("Content-Type", "application/octet-stream")
	h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": string(name)}))
	h.Set("Content-Length", strconv.Itoa(len(data)))
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set("Cache-Control", "no-store")
	w.Write(data)
}

func humanSize(n int64) string {
	if n >= 1<<20 && n%(1<<20) == 0 {
		return strconv.FormatInt(n>>20, 10) + " MB"
	}
	if n >= 1<<10 {
		return strconv.FormatInt(n>>10, 10) + " KB"
	}
	return strconv.FormatInt(n, 10) + " bytes"
}
