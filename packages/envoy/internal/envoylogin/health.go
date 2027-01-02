package envoylogin

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/metrics"
)

var errStarting = errors.New("the program is starting")

type health struct {
	sets  *natslogin.Sets
	waits atomic.Pointer[error]
}

func newHealth(sets *natslogin.Sets) *health {
	h := &health{sets: sets}
	h.waitFor(errStarting)
	return h
}

func (h *health) waitFor(err error) { h.waits.Store(&err) }

func (h *health) ready() error {
	if err := *h.waits.Load(); err != nil {
		return err
	}
	return h.sets.JudgeReady()
}

func routes(registry *metrics.Registry, health *health) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", registry.Handler())
	mux.Handle("GET /livez", natscallout.Livez(health.sets.Running))
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if err := health.ready(); err != nil {
			http.Error(w, strings.ReplaceAll(err.Error(), "\n", "; "), http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ready")
	})
	return mux
}
