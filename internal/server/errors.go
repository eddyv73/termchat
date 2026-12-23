package server

import (
	"encoding/json"
	"errors"
	"net/http"

	"termchat/internal/proto"
)

// apiErr is an error that is safe to show to the client.
type apiErr struct {
	Code   string
	Msg    string
	Status int // HTTP status override; 0 = derived from Code
}

func (e *apiErr) Error() string { return e.Code + ": " + e.Msg }

func errBadRequest(msg string) *apiErr { return &apiErr{Code: proto.ErrBadRequest, Msg: msg} }
func errAuth(msg string) *apiErr       { return &apiErr{Code: proto.ErrAuth, Msg: msg} }
func errForbidden(msg string) *apiErr  { return &apiErr{Code: proto.ErrForbidden, Msg: msg} }
func errNotFound(msg string) *apiErr   { return &apiErr{Code: proto.ErrNotFound, Msg: msg} }
func errConflict(msg string) *apiErr   { return &apiErr{Code: proto.ErrConflict, Msg: msg} }
func errInvite(msg string) *apiErr     { return &apiErr{Code: proto.ErrInvite, Msg: msg} }
func errTooLarge(msg string) *apiErr   { return &apiErr{Code: proto.ErrTooLarge, Msg: msg} }

var errInternal = &apiErr{Code: proto.ErrInternal, Msg: "Error interno del servidor."}

// toAPIErr maps any error to a client-safe one; unexpected errors are
// logged and hidden behind a generic internal error.
func (s *Server) toAPIErr(err error) *apiErr {
	var ae *apiErr
	if errors.As(err, &ae) {
		return ae
	}
	s.log.Printf("error interno: %v", err)
	return errInternal
}

func (e *apiErr) httpStatus() int {
	if e.Status != 0 {
		return e.Status
	}
	switch e.Code {
	case proto.ErrBadRequest:
		return http.StatusBadRequest
	case proto.ErrAuth:
		return http.StatusUnauthorized
	case proto.ErrForbidden, proto.ErrInvite:
		return http.StatusForbidden
	case proto.ErrNotFound:
		return http.StatusNotFound
	case proto.ErrConflict:
		return http.StatusConflict
	case proto.ErrTooLarge:
		return http.StatusRequestEntityTooLarge
	}
	return http.StatusInternalServerError
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, e *apiErr) {
	writeJSON(w, e.httpStatus(), proto.ErrorData{Code: e.Code, Message: e.Msg})
}
