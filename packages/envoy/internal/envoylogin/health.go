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

// health is why the program is not ready: what its start waits for, or why the judge sees no sign-in.
type health struct {
	sets  *natslogin.Sets
	waits atomic.Pointer[error]
}

func newHealth(sets *natslogin.Sets) *health {
	h := &health{sets: sets}
	h.waitFor(errStarting)
	return h
}

// waitFor is what the start waits for from now on, nil once it waits for nothing.
func (h *health) waitFor(err error) { h.waits.Store(&err) }

func (h *health) ready() error {
	if err := *h.waits.Load(); err != nil {
		return err
	}
	return h.sets.JudgeReady()
}

// routes are GET /metrics, GET /livez (natscallout.Livez) and GET /readyz, which is 200 while the program is ready and
// else 503 with why not, in one line.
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
