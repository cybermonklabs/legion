package envoylogin

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"

	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/natslogin"
	"github.com/sjawhar/envoy/internal/metrics"
)

var (
	errStarting  = errors.New("the program is starting")
	errStopping  = errors.New("the program is stopping")
	errOnlyItOut = errors.New("the hub gives this copy no answer, and another copy stands in the hub's login: check this copy's BROKER_NATS_URLS")
)

type health struct {
	sets   *natslogin.Sets
	waits  atomic.Pointer[error]
	others func(context.Context) (bool, error)
	ready  atomic.Bool
}

func newHealth(sets *natslogin.Sets, others func(context.Context) (bool, error)) *health {
	h := &health{sets: sets, others: others}
	h.waitFor(errStarting)
	return h
}

func (h *health) waitFor(err error) { h.waits.Store(&err) }

func (h *health) check(ctx context.Context) error {
	switch err := *h.waits.Load(); {
	case err != nil:
		return err
	case h.others == nil:
		return h.sets.JudgeReady()
	case h.ready.Load():
		return nil
	}
	if err := h.sets.LoginReady(); err != nil {
		return err
	}
	if h.sets.Holds() {
		return natscallout.ErrLoginRefused
	}
	if !h.sets.Stood() {
		switch others, err := h.others(ctx); {
		case err != nil:
			return fmt.Errorf("the hub gives this copy no answer, and whether another copy stands in the hub's login cannot be read: %w", err)
		case others:
			return errOnlyItOut
		}
	}
	h.ready.Store(true)
	return nil
}

func routes(registry *metrics.Registry, health *health) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", registry.Handler())
	mux.Handle("GET /livez", natscallout.Livez(health.sets.Running))
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if err := health.check(r.Context()); err != nil {
			http.Error(w, strings.ReplaceAll(err.Error(), "\n", "; "), http.StatusServiceUnavailable)
			return
		}
		fmt.Fprintln(w, "ready")
	})
	return mux
}
