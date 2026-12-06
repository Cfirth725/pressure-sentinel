// Package server exposes authenticated HTTP JSON endpoints for real-time barometric status,
// historical telemetry queries, and container health checks.
package server

import (
	"crypto/subtle"
	"encoding/json"
	"log"
	"net/http"
	"strconv"
	"strings"

	"github.com/Cfirth725/pressure-sentinel/internal/collector"
	"github.com/Cfirth725/pressure-sentinel/internal/db"
)

// ====================================================================
// -- HTTP ROUTER & SECURITY MIDDLEWARE --
// ====================================================================

// Server encapsulates the HTTP multiplexer, DAO reference, and API authentication key.
type Server struct {
	mux    *http.ServeMux
	store  *db.Store
	apiKey string
}

// New constructs and registers all HTTP routes for Pressure Sentinel.
func New(store *db.Store, apiKey string) *Server {
	s := &Server{
		mux:    http.NewServeMux(),
		store:  store,
		apiKey: apiKey,
	}

	// Unauthenticated liveness probe for Docker healthchecks
	s.mux.HandleFunc("GET /health", s.handleHealth)

	// Authenticated telemetry endpoints
	s.mux.Handle("GET /status", s.requireAPIKey(http.HandlerFunc(s.handleStatus)))
	s.mux.Handle("GET /history", s.requireAPIKey(http.HandlerFunc(s.handleHistory)))

	return s
}

// Handler returns the configured root http.Handler.
func (s *Server) Handler() http.Handler {
	return s.mux
}

// requireAPIKey enforces constant-time X-API-Key (or Bearer token) authentication on protected routes.
func (s *Server) requireAPIKey(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		provided := strings.TrimSpace(r.Header.Get("X-API-Key"))
		if provided == "" {
			if auth := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(auth, "Bearer ") {
				provided = strings.TrimSpace(strings.TrimPrefix(auth, "Bearer "))
			}
		}

		if subtle.ConstantTimeCompare([]byte(provided), []byte(s.apiKey)) != 1 {
			log.Printf("[SECURE] Rejected unauthorized %s %s request from %s", r.Method, r.URL.Path, r.RemoteAddr)
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized: invalid or missing API key"})
			return
		}

		next.ServeHTTP(w, r)
	})
}

// ====================================================================
// -- ENDPOINT HANDLERS --
// ====================================================================

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleStatus(w http.ResponseWriter, r *http.Request) {
	status, err := s.store.GetCurrentStatus(r.Context(), collector.WmoSeverityRank, collector.GetWmoDescription)
	if err != nil {
		log.Printf("[ERROR] Failed to evaluate barometric status: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to evaluate status"})
		return
	}

	writeJSON(w, http.StatusOK, status)
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	limit := 96 // Default 24 hours of 15-minute readings
	if rawLimit := r.URL.Query().Get("limit"); rawLimit != "" {
		if parsed, err := strconv.Atoi(rawLimit); err == nil && parsed > 0 {
			limit = parsed
		}
	}

	records, err := s.store.GetRecentHistory(r.Context(), limit)
	if err != nil {
		log.Printf("[ERROR] Failed to query barometric history: %v", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "failed to query history"})
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"count":   len(records),
		"records": records,
	})
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
