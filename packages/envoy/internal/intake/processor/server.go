package processor

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/intake/admin"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
)

// The program's lines of its start and its stop.
const (
	StartedLine = "intake processor started"
	ReadyLine   = "intake processor ready"
	StoppedLine = "intake processor stopped"
)

// The health answers' Error of the processor's states (R19): what a starting processor waits for,
// the required gate that fails from the first signal on, and the gate of the hand-over's reader,
// which names why the reader cannot read (handover.Reader.Stalled).
const (
	waitingForStores = "waiting for NATS and the processor's stores and durables"
	stoppingGate     = "required gate accepting failing: processor stopping"
	natsGate         = "required gate nats failing"
	readerGate       = "gate handover_reader failing: the hand-over's reader cannot read"
)

// Server serves the processor's metrics, GET /healthz and GET /readyz on its metrics port with
// listenerwire.Health and INFRA-8590's route policy, and owns the processor's stop order (R19).
// The program bounds Stop with serviceboot.Run; this type installs no signal handler.
type Server struct {
	http      *http.Server
	admin     *admin.Server
	logger    *slog.Logger
	registry  *metrics.Registry
	errors    chan error
	mu        sync.RWMutex
	health    listenerwire.Health
	connected func() bool
	stalled   func() error
	drain     func(context.Context) error
	stopping  bool
}

// NewServer is the server of the metrics port listen, serving registry, starting: it answers
// HealthStarting, naming what it waits for, until Ready.
func NewServer(listen string, registry *metrics.Registry, logger *slog.Logger) *Server {
	if logger == nil {
		logger = slog.Default()
	}
	if registry == nil {
		registry = metrics.New()
	}
	s := &Server{
		logger:   logger,
		registry: registry,
		errors:   make(chan error, 1),
		health:   listenerwire.Health{Status: listenerwire.HealthStarting, Error: waitingForStores},
	}
	s.http = &http.Server{Addr: listen, Handler: s.HealthHandler(), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second}
	return s
}

// Open serves the metrics port before the processor opens anything else, so a starting
// processor answers its health.
func (s *Server) Open() error {
	listener, err := net.Listen("tcp", s.http.Addr)
	if err != nil {
		return err
	}
	go func() {
		if err := s.http.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
			s.errors <- err
		}
	}()
	s.logger.Info(StartedLine, "metrics_listen", listener.Addr().String())
	return nil
}

// Errors reports a metrics listener that stopped unexpectedly; a stop reports nothing.
func (s *Server) Errors() <-chan error { return s.errors }

// Waiting names what the starting processor waits for, without declaring it ready.
func (s *Server) Waiting(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stopping {
		s.health.Error = reason
	}
}

// Ready declares the processor ready once its stores are open and its hook list read: connected
// and stalled, why the hand-over's reader could not read (Processor.Stalled, nil where it reads),
// are read without network I/O, and drain is the processor's stop, which Stop runs. A stop that
// won a race with the start keeps it from becoming ready.
func (s *Server) Ready(connected func() bool, stalled func() error, drain func(context.Context) error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.drain = drain
	if s.stopping {
		return
	}
	s.connected, s.stalled = connected, stalled
	s.health = listenerwire.Health{Status: listenerwire.HealthHealthy}
	s.logger.Info(ReadyLine)
}

// HealthHandler serves the metrics and the health wire contract by INFRA-8590's route policy:
// starting and degraded answer /healthz 200 and /readyz 503, healthy 200 on both, a healthy
// processor whose NATS connection is down answers degraded with its required gate nats failing,
// and one whose hand-over reader stalled answers degraded naming the stall.
func (s *Server) HealthHandler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/metrics", s.registry.Handler())
	for _, path := range []string{"/healthz", "/readyz"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				w.Header().Set("Allow", http.MethodGet)
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			s.mu.RLock()
			health, connected, stalled := s.health, s.connected, s.stalled
			s.mu.RUnlock()
			if health.Status == listenerwire.HealthHealthy && connected != nil && !connected() {
				health = listenerwire.Health{Status: listenerwire.HealthDegraded, Error: natsGate}
			}
			if health.Status == listenerwire.HealthHealthy && stalled != nil {
				if err := stalled(); err != nil {
					health = listenerwire.Health{Status: listenerwire.HealthDegraded, Error: readerGate + ": " + err.Error()}
				}
			}
			status := http.StatusOK
			if health.Status == listenerwire.HealthUnhealthy || (path == "/readyz" && health.Status != listenerwire.HealthHealthy) {
				status = http.StatusServiceUnavailable
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(health)
		})
	}
	return mux
}

// Stop is the processor's stop order from the first signal: it answers degraded, with its
// required gate accepting failing, before anything else, closes the admin port, runs the
// processor's drain (Ready), and then closes the metrics port, attempting every stage even if
// an earlier one fails. serviceboot.Run bounds it with DrainLimit, even where the drain ignores ctx.
func (s *Server) Stop(ctx context.Context) error {
	s.mu.Lock()
	s.stopping = true
	s.health = listenerwire.Health{Status: listenerwire.HealthDegraded, Error: stoppingGate}
	drain := s.drain
	s.mu.Unlock()
	var stopped error
	if s.admin != nil {
		if err := s.admin.Stop(ctx); err != nil {
			stopped = errors.Join(stopped, fmt.Errorf("stop intake admin HTTP: %w", err))
		}
	}
	if drain != nil {
		if err := drain(ctx); err != nil {
			stopped = errors.Join(stopped, fmt.Errorf("drain intake processor: %w", err))
		}
	}
	if err := s.http.Shutdown(ctx); err != nil {
		stopped = errors.Join(stopped, fmt.Errorf("stop intake metrics HTTP: %w", err))
	}
	if stopped != nil {
		return stopped
	}
	s.logger.Info(StoppedLine)
	return nil
}
