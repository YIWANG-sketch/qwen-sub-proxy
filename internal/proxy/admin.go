package proxy

import (
	"io"
	"net/http"
	"time"
)

func (s *Server) handleAdmin(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	status := http.StatusOK
	defer func() { s.logRequest(r, status, started) }()

	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/admin/v1/config":
		s.writeAdminConfig(w)
	case r.Method == http.MethodPut && r.URL.Path == "/admin/v1/config":
		status = s.putAdminConfig(w, r)
	case r.Method == http.MethodPost && r.URL.Path == "/admin/v1/reload":
		status = s.postAdminReload(w)
	default:
		status = http.StatusNotFound
		writeError(w, status, "invalid_request_error", "not_found", "unknown route")
	}
}

func (s *Server) writeAdminConfig(w http.ResponseWriter) {
	restart := []string{}
	if s.opts.RestartRequired != nil {
		if names := s.opts.RestartRequired(); names != nil {
			restart = names
		}
	}
	writeJSON(w, http.StatusOK, s.settings().Redacted(restart))
}

func (s *Server) putAdminConfig(w http.ResponseWriter, r *http.Request) int {
	if s.opts.ReplaceConfig == nil {
		writeError(w, http.StatusNotFound, "invalid_request_error", "not_found", "unknown route")
		return http.StatusNotFound
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, s.maxBody()))
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", "invalid_body", "cannot read request body")
		return http.StatusBadRequest
	}
	if err := s.opts.ReplaceConfig(body); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", "invalid_config", "configuration was rejected")
		return http.StatusBadRequest
	}
	s.writeAdminConfig(w)
	return http.StatusOK
}

func (s *Server) postAdminReload(w http.ResponseWriter) int {
	if s.opts.Reload == nil {
		writeError(w, http.StatusNotFound, "invalid_request_error", "not_found", "unknown route")
		return http.StatusNotFound
	}
	if err := s.opts.Reload(); err != nil {
		writeError(w, http.StatusBadRequest, "invalid_request_error", "invalid_config", "configuration was rejected")
		return http.StatusBadRequest
	}
	s.writeAdminConfig(w)
	return http.StatusOK
}
