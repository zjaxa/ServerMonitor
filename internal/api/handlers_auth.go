package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/jay/servermonitor/internal/auth"
)

type authCredentialsRequest struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

func (s *apiServer) handleAuthStatus(w http.ResponseWriter, r *http.Request) {
	needsSetup, err := s.auth.NeedsSetup(r.Context())
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "failed to check auth status")
		return
	}

	username, ok := s.auth.VerifyRequest(r)
	resp := map[string]any{
		"needs_setup":   needsSetup,
		"authenticated": ok,
	}
	if ok {
		resp["username"] = username
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *apiServer) handleAuthSetup(w http.ResponseWriter, r *http.Request) {
	var req authCredentialsRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	if err := s.auth.SetupAdmin(r.Context(), req.Username, req.Password); err != nil {
		switch {
		case errors.Is(err, auth.ErrAlreadySetup):
			writeJSONError(w, http.StatusConflict, err.Error())
		case errors.Is(err, auth.ErrInvalidUsername),
			errors.Is(err, auth.ErrPasswordTooShort),
			errors.Is(err, auth.ErrPasswordTooLong):
			writeJSONError(w, http.StatusBadRequest, err.Error())
		default:
			writeJSONError(w, http.StatusInternalServerError, "failed to initialize administrator")
		}
		return
	}

	cleanUser := strings.TrimSpace(req.Username)
	if token, err := s.auth.Authenticate(r.Context(), r.RemoteAddr, cleanUser, req.Password); err == nil {
		s.auth.SetSessionCookie(w, token)
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"ok":       true,
		"username": cleanUser,
	})
}

func (s *apiServer) handleAuthLogin(w http.ResponseWriter, r *http.Request) {
	var req authCredentialsRequest
	if err := decodeJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, err.Error())
		return
	}

	token, err := s.auth.Authenticate(r.Context(), r.RemoteAddr, req.Username, req.Password)
	if err != nil {
		switch {
		case errors.Is(err, auth.ErrRateLimited):
			writeJSONError(w, http.StatusTooManyRequests, err.Error())
		case errors.Is(err, auth.ErrInvalidCredentials):
			writeJSONError(w, http.StatusUnauthorized, err.Error())
		default:
			writeJSONError(w, http.StatusInternalServerError, "authentication failed")
		}
		return
	}

	s.auth.SetSessionCookie(w, token)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":       true,
		"username": strings.TrimSpace(req.Username),
	})
}

func (s *apiServer) handleAuthLogout(w http.ResponseWriter, _ *http.Request) {
	s.auth.ClearSessionCookie(w)
	writeJSON(w, http.StatusOK, map[string]any{"ok": true})
}
