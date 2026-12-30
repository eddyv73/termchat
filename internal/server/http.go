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

	"github.com/eddyv73/termchat/internal/proto"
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

// allowAuth applies the per-IP limit on login, register and password
// attempts.
func (s *Server) allowAuth(w http.ResponseWriter, r *http.Request) bool {
	return allow(w, s.limiter, clientIP(r))
}

// allow answers 429 ErrRateLimit when key is over l's limit.
func allow(w http.ResponseWriter, l *rateLimiter, key string) bool {
	if l == nil || l.allow(key) {
		return true
	}
	w.Header().Set("Retry-After", "60")
	writeErr(w, errRateLimit())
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

// authUser resolves the bearer token of a request. A session that still
// owes a password change is rejected unless allowMustChange is set (only
// the endpoints that get the account out of that state set it).
func (s *Server) authUser(r *http.Request, allowMustChange bool) (session, *apiErr) {
	h := r.Header.Get("Authorization")
	const prefix = "Bearer "
	if len(h) <= len(prefix) || !strings.EqualFold(h[:len(prefix)], prefix) {
		return session{}, errAuth("Falta el token de sesión.")
	}
	ses, ok, err := s.lookupSession(strings.TrimSpace(h[len(prefix):]), clientIP(r))
	if err != nil {
		return ses, s.toAPIErr(err)
	}
	if !ok {
		return ses, errBadSession
	}
	if ses.MustChange && !allowMustChange {
		return ses, errMustChange
	}
	return ses, nil
}

// checkNewPassword enforces the password rules shared by registration and
// password changes.
func checkNewPassword(p string) *apiErr {
	if utf8.RuneCountInString(p) < minPasswordChars {
		return errBadRequest("La contraseña debe tener al menos 8 caracteres.")
	}
	if len(p) > maxPasswordBytes {
		return errBadRequest("La contraseña es demasiado larga.")
	}
	return nil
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
	if e := checkNewPassword(req.Password); e != nil {
		writeErr(w, e)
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
	resp, err := s.createUser(name, pass, req.Invite, req.PubKey, clientIP(r))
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
func (s *Server) createUser(name, pass, invite, pubkey, addr string) (proto.AuthResp, error) {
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
	token, err := s.newSession(tx, id, addr)
	if err != nil {
		return resp, err
	}
	if err := tx.Commit(); err != nil {
		return resp, err
	}
	resp = proto.AuthResp{Token: token, User: proto.User{ID: id, Name: name, Admin: first}}
	s.log.Printf("usuario registrado: %s (id %d, admin=%v)", name, id, first)
	s.known[id] = resp.User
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
	var mustChange bool
	err := s.db.QueryRow(`SELECT id, name, admin, disabled, must_change, pass FROM users WHERE name = ?`, name).
		Scan(&u.ID, &u.Name, &u.Admin, &u.Disabled, &mustChange, &pass)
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
	// Only someone who knows the password learns that the account is
	// disabled. newSession checks again, atomically.
	if u.Disabled {
		writeErr(w, errDisabled())
		return
	}
	if err := s.purgeExpiredSessions(); err != nil {
		writeErr(w, s.toAPIErr(err))
		return
	}
	token, err := s.newSession(s.db, u.ID, clientIP(r))
	if err != nil {
		writeErr(w, s.toAPIErr(err))
		return
	}
	writeJSON(w, http.StatusOK, proto.AuthResp{Token: token, User: u, MustChangePassword: mustChange})
}

// handlePassword changes the caller's password. Every other session of the
// user is revoked and this one gets a new token, so a token that leaked
// before the change is useless afterwards.
func (s *Server) handlePassword(w http.ResponseWriter, r *http.Request) {
	ses, e := s.authUser(r, true)
	if e != nil {
		writeErr(w, e)
		return
	}
	// Both limits apply: the token alone must not allow guessing the
	// current password at speed, from one address or from many.
	if !s.allowAuth(w, r) || !allow(w, s.pwLimit, strconv.FormatInt(ses.User.ID, 10)) {
		return
	}
	var req proto.PasswordReq
	if e := s.readJSON(w, r, &req); e != nil {
		writeErr(w, e)
		return
	}
	if e := checkNewPassword(req.New); e != nil {
		writeErr(w, e)
		return
	}
	if req.New == req.Old {
		writeErr(w, errBadRequest("La contraseña nueva debe ser distinta de la actual."))
		return
	}
	var pass string
	if err := s.db.QueryRow(`SELECT pass FROM users WHERE id = ?`, ses.User.ID).Scan(&pass); err != nil {
		writeErr(w, s.toAPIErr(err))
		return
	}
	select {
	case s.hashSem <- struct{}{}:
	case <-r.Context().Done():
		return
	}
	ok := len(req.Old) <= maxPasswordBytes && verifyPassword(pass, req.Old)
	<-s.hashSem
	if !ok {
		// Not ErrAuth: for the client 401 means the token is dead.
		writeErr(w, errForbidden("La contraseña actual no es correcta."))
		return
	}
	newPass, err := s.hash(r, req.New)
	if err != nil {
		writeErr(w, s.toAPIErr(err))
		return
	}
	s.mu.Lock()
	token, err := s.changePassword(ses, pass, newPass, clientIP(r))
	s.mu.Unlock()
	if err != nil {
		writeErr(w, s.toAPIErr(err))
		return
	}
	writeJSON(w, http.StatusOK, proto.AuthResp{Token: token, User: ses.User})
}

// changePassword stores the new hash, rotates the token of the calling
// session and revokes the rest. Caller holds s.mu.
func (s *Server) changePassword(ses session, oldHash, newHash, addr string) (string, error) {
	token, th, err := newToken()
	if err != nil {
		return "", err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	// Matching the old hash makes two concurrent changes resolve to one.
	res, err := tx.Exec(`UPDATE users SET pass = ?, must_change = 0 WHERE id = ? AND pass = ? AND disabled = 0`,
		newHash, ses.User.ID, oldHash)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return "", errBadSession
	}
	res, err = tx.Exec(`UPDATE sessions SET token_hash = ?, last_seen = ?, addr = ? WHERE id = ? AND user_id = ?`,
		th, s.nowMillis(), addr, ses.ID, ses.User.ID)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return "", errBadSession
	}
	if _, err := dbRevokeSessions(tx, ses.User.ID, ses.ID); err != nil {
		return "", err
	}
	if err := tx.Commit(); err != nil {
		return "", err
	}
	s.log.Printf("%s cambió su contraseña", ses.User.Name)
	s.closeSessions(ses.User.ID, func(id int64) bool { return id != ses.ID }, "La contraseña cambió; inicia sesión de nuevo.")
	return token, nil
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	ses, e := s.authUser(r, true)
	if e != nil {
		writeErr(w, e)
		return
	}
	s.mu.Lock()
	_, err := s.db.Exec(`DELETE FROM sessions WHERE id = ?`, ses.ID)
	if err == nil {
		s.closeSessions(ses.User.ID, func(id int64) bool { return id == ses.ID }, "Sesión cerrada.")
	}
	s.mu.Unlock()
	if err != nil {
		writeErr(w, s.toAPIErr(err))
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusNoContent)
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
	ses, e := s.authUser(r, false)
	if e != nil {
		writeErr(w, e)
		return
	}
	u := ses.User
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
	var replyTo int64
	if v := r.URL.Query().Get("reply_to"); v != "" {
		if replyTo, err = strconv.ParseInt(v, 10, 64); err != nil {
			writeErr(w, errBadRequest("Identificador de mensaje inválido (reply_to)."))
			return
		}
	}
	s.mu.Lock()
	_, err = s.requireMember(convID, u.ID)
	if err == nil {
		err = s.checkReplyTarget(convID, replyTo)
	}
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
	msg, err := s.storeFile(u, convID, name, buf.Bytes(), replyTo)
	if err != nil {
		writeErr(w, s.toAPIErr(err))
		return
	}
	writeJSON(w, http.StatusOK, msg)
}

// storeFile seals data to disk and posts the message that carries it.
// replyTo (0 = none) was validated by the caller; if the original is deleted
// while the upload is in flight the answer simply shows it as gone.
func (s *Server) storeFile(u proto.User, convID int64, name string, data []byte, replyTo int64) (proto.Message, error) {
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
	msg, err = s.insertMessage(convID, u, "", &proto.File{ID: id, Name: name, Size: int64(len(data))}, replyTo)
	if err != nil {
		return msg, err
	}
	done = true
	s.toMembers(convID, proto.EvMessage, msg, nil, "")
	return msg, nil
}

func (s *Server) handleDownload(w http.ResponseWriter, r *http.Request) {
	ses, e := s.authUser(r, false)
	if e != nil {
		writeErr(w, e)
		return
	}
	u := ses.User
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
