package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// DrainLimit is how long a stop may take: the longest wait of a send that runs, and two seconds to
// send its answer and close.
const DrainLimit = native.RolePassWait + 2*time.Second

// Run serves until ctx ends, and then drains. The NATS connection is made in the background and
// again after each loss, so Run ends early only where a setting or the HTTP address does not serve.
func Run(ctx context.Context, values Values, logger *slog.Logger) error {
	listener, err := net.Listen("tcp", values.Listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	conn, err := dial(values, logger)
	if err != nil {
		return err
	}
	defer conn.Close()
	return runOn(ctx, conn, listener, values.Trusted, logger)
}

func dial(values Values, logger *slog.Logger) (*nats.Conn, error) {
	return bus.Dial("envoy-role-service", values.NATSURLs, values.lookup, bus.WithCredential(natscred.RoleService(values.credential), nil),
		bus.WithInboxPrefix(natsgrant.RoleServiceInbox), bus.WithConnectInBackground(), bus.WithSilentCutDetection(),
		bus.WithPromptFirstReconnect(), bus.WithLogger(logger))
}

func runOn(ctx context.Context, conn *nats.Conn, listener net.Listener, trusted TrustedScopes, logger *slog.Logger) error {
	registry := metrics.New()
	sends := NewSends(registry)
	endpoint, err := Serve(conn, NewPass(conn, logger, sends), trusted, sends, logger)
	if err != nil {
		return err
	}
	var stopping atomic.Bool
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: routes(registry, func() string {
		switch {
		case stopping.Load():
			return "stopping"
		case !conn.IsConnected():
			return "no NATS connection"
		case !endpoint.subscribed():
			return "NATS has not confirmed the subscription"
		}
		return ""
	})}
	failed := make(chan error, 1)
	go func() { failed <- server.Serve(listener) }()
	logger.Info("role service started", "listen", listener.Addr().String())
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var served error
	select {
	case <-ctx.Done():
	case served = <-failed:
		cancel()
	}
	stopped := serviceboot.Run(ctx, DrainLimit, func(ctx context.Context) error {
		stopping.Store(true)
		return errors.Join(endpoint.Stop(ctx), drain(ctx, conn), server.Shutdown(ctx))
	})
	if err := errors.Join(served, stopped); err != nil {
		return err
	}
	logger.Info("role service stopped")
	return nil
}

func drain(ctx context.Context, conn *nats.Conn) error {
	if !conn.IsConnected() {
		return nil
	}
	closed := conn.StatusChanged(nats.CLOSED)
	defer conn.RemoveStatusListener(closed)
	if err := conn.Drain(); err != nil {
		return err
	}
	select {
	case <-closed:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func routes(registry *metrics.Registry, notReady func() string) http.Handler {
	registry.NewGaugeFunc(ReadyMetric, "Whether the role service is ready for a send: 1 while /readyz answers 200, else 0.", func() int64 {
		if notReady() != "" {
			return 0
		}
		return 1
	})
	answer := func(w http.ResponseWriter, failing int) {
		health, status := listenerwire.Health{Status: listenerwire.HealthHealthy}, http.StatusOK
		if reason := notReady(); reason != "" {
			health, status = listenerwire.Health{Status: listenerwire.HealthDegraded, Error: reason}, failing
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(health)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { answer(w, http.StatusOK) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) { answer(w, http.StatusServiceUnavailable) })
	mux.Handle("GET /metrics", registry.Handler())
	return mux
}
