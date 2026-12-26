package server

import (
	"cmp"
	"encoding/json"
	"net/http"

	"github.com/sjawhar/envoy/internal/buildversion"
)

// Health reports the role service's liveness, readiness, generation and build identity without secrets.
type Health struct {
	Status     string `json:"status"`
	Ready      bool   `json:"ready"`
	Generation uint64 `json:"generation"`
	Commit     string `json:"commit,omitempty"`
	Version    string `json:"version"`
	Reason     string `json:"reason,omitempty"`
}

// Handler serves /healthz, /readyz and /metrics.
func (s *Supervisor) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.serveHealth)
	mux.HandleFunc("GET /readyz", s.serveReady)
	mux.Handle("GET /metrics", s.metrics.Handler())
	return mux
}

func (s *Supervisor) snapshot() Health {
	build := buildversion.Current()
	s.mu.RLock()
	generation := s.generation
	reason := s.reason
	s.mu.RUnlock()
	ready := s.Ready()
	if !ready {
		generation = 0
	}
	status := "not_ready"
	if ready {
		status = "ready"
		reason = ""
	}
	return Health{
		Status:     status,
		Ready:      ready,
		Generation: generation,
		Commit:     cmp.Or(build.Commit, build.Revision),
		Version:    buildversion.String(),
		Reason:     reason,
	}
}

func (s *Supervisor) serveHealth(w http.ResponseWriter, _ *http.Request) {
	writeHealth(w, http.StatusOK, s.snapshot())
}

func (s *Supervisor) serveReady(w http.ResponseWriter, _ *http.Request) {
	health := s.snapshot()
	code := http.StatusServiceUnavailable
	if health.Ready {
		code = http.StatusOK
	}
	writeHealth(w, code, health)
}

func writeHealth(w http.ResponseWriter, status int, health Health) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(health)
}
