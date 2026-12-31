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
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsversion"
)

// DrainLimit is how long a stop may take: the longest wait of a send that runs, and two seconds to
// send its answer and close.
const DrainLimit = native.RolePassWait + 2*time.Second

// Run serves until ctx ends, and then drains. The NATS connections are made in the background and
// again after each loss, so Run ends early only where the HTTP address does not serve. It calls failing before
// it drains for that reason.
func Run(ctx context.Context, values Values, failing func(), logger *slog.Logger) error {
	listener, err := net.Listen("tcp", values.Listen)
	if err != nil {
		return err
	}
	defer listener.Close()
	return RunOn(ctx, listener, &Shifts{
		Trusted: values.Trusted, Left: loginLeft, Options: roleservice.Options{Charge: chargeOf(values.Limit)},
		Calls: func() (*nats.Conn, error) {
			option, _ := natscred.RoleService(values.credential)
			return connect("envoy-role-service", values.NATSURLs, option, natsgrant.RoleServiceInbox, logger)
		},
		Stores: func() (*nats.Conn, error) { return ConnectStores(values, logger) },
		Hub: func(ctx context.Context, conn *nats.Conn) error {
			return bus.NewHubGate(natsversion.ServiceRoleService, func() *nats.Conn { return conn }).Serving(ctx)
		},
		Open: rolestore.Open,
	}, failing, logger)
}

// ConnectStores signs in to NATS by the login that writes the role stores. The connection is never made again.
func ConnectStores(values Values, logger *slog.Logger) (*nats.Conn, error) {
	option, _ := natscred.RoleStorage(values.credential)
	return connect("envoy-role-service-stores", values.NATSURLs, option, natsgrant.RoleStorageInbox, logger)
}

func connect(name string, urls []string, credential nats.Option, inbox string, logger *slog.Logger) (*nats.Conn, error) {
	return bus.DialOnce(urls, nats.Name(name), credential, nats.CustomInboxPrefix(inbox),
		nats.Timeout(5*time.Second), nats.PingInterval(time.Second), nats.MaxPingsOutstanding(2), nats.FlusherTimeout(5*time.Second),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			logger.Error("NATS reports an error on a connection", "connection", name, "error", err)
		}))
}

// RunOn is Run on an HTTP listener and with shifts of the caller's own, which say how the service connects, when
// a login ends and what the hub allows.
func RunOn(ctx context.Context, listener net.Listener, shifts *Shifts, failing func(), logger *slog.Logger) error {
	registry := metrics.New()
	shifts.Sends = NewSends(registry)
	shifts.Options.Now, shifts.Options.Logger, shifts.Options.Signals = time.Now, logger, roleservice.NewSignals(registry)
	shifts.seen = rolestore.NewSeen(time.Now)
	working, endWork := context.WithCancel(context.WithoutCancel(ctx))
	defer endWork()
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		shifts.Run(working)
	}()
	var stopping atomic.Bool
	server := &http.Server{ReadHeaderTimeout: 5 * time.Second, Handler: routes(registry, func() string {
		if stopping.Load() {
			return "stopping"
		}
		return shifts.NotReady()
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
		failing()
		cancel()
	}
	stopped := serviceboot.Run(ctx, DrainLimit, func(ctx context.Context) error {
		stopping.Store(true)
		endWork()
		var answered error
		select {
		case <-ended:
		case <-ctx.Done():
			answered = ctx.Err()
		}
		return errors.Join(answered, server.Shutdown(ctx))
	})
	if err := errors.Join(served, stopped); err != nil {
		return err
	}
	logger.Info("role service stopped")
	return nil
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
