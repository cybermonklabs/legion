package receiver

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
)

// DrainLimit leaves two seconds before Cloud Run sends SIGKILL.
const DrainLimit = 8 * time.Second

// maxRequestHeaderBytes bounds the request line and headers the public server reads
// (http.Server.MaxHeaderBytes): net/http answers a request above it 431 before any handler runs,
// and Server records that refusal (Ready). GitHub's X-GitHub-Event, X-GitHub-Hook-ID and
// X-GitHub-Hook-Installation-Target-Type become headers of the stored delivery, whose block
// nats-server refuses above 65,535 bytes. net/http reads up to 8 KiB past the bound: 4,096 bytes
// of its own slop (initialReadLimitSize), and on a kept-alive connection up to 4,096 bytes of the
// next request that it reads ahead before it arms the bound. A stored delivery's headers that copy
// nothing from the request take under 1 KiB (delivery.Message), so every request net/http reads
// gives a block within 57 KiB. GitHub's and Slack's own request heads take under 1 KiB.
const maxRequestHeaderBytes = 48 << 10

// Server owns the receiver's listeners and service-specific stop order. The
// program bounds Stop with serviceboot.Run; this type installs no signal handler.
type Server struct {
	public, observations *http.Server
	clock                clock.Clock
	logger               *slog.Logger
	registry             *metrics.Registry
	mu                   sync.RWMutex
	health               listenerwire.Health
	handler              http.Handler
	refusedByServer      func(delivery.Route, int)
	connected            func() bool
	drain                func() error
	stopping             bool
	stopHeartbeat        chan struct{}
	heartbeatDone        chan struct{}
	errors               chan error
	opened               bool
}

func NewServer(public, observations string, registry *metrics.Registry, logger *slog.Logger, c clock.Clock) *Server {
	if c == nil {
		c = clock.Real()
	}
	if logger == nil {
		logger = slog.Default()
	}
	if registry == nil {
		registry = metrics.New()
	}
	s := &Server{clock: c, logger: logger, registry: registry, health: listenerwire.Health{Status: listenerwire.HealthStarting, Error: "waiting for NATS, intake stores and processor durables"}, stopHeartbeat: make(chan struct{}), heartbeatDone: make(chan struct{}), errors: make(chan error, 2)}
	s.public = &http.Server{Addr: public, Handler: http.HandlerFunc(s.serve), ReadHeaderTimeout: 7 * time.Second, WriteTimeout: 8 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: maxRequestHeaderBytes}
	s.public.Protocols = new(http.Protocols)
	s.public.Protocols.SetHTTP1(true)
	s.public.Protocols.SetUnencryptedHTTP2(true)
	s.public.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		c := conn.(*requestConnection)
		c.refusedByServer = s.recordServerRefusal
		return context.WithValue(ctx, firstByteKey{}, c)
	}
	s.public.ConnState = func(conn net.Conn, state http.ConnState) {
		if state == http.StateIdle {
			conn.(*requestConnection).reset()
		}
	}
	s.observations = &http.Server{Addr: observations, Handler: s.HealthHandler(), ReadHeaderTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second, IdleTimeout: 60 * time.Second}
	return s
}

// Open serves health before dependencies are opened. Public requests get 503
// until Ready installs the verified, durable-store handler.
func (s *Server) Open() error {
	observations, err := net.Listen("tcp", s.observations.Addr)
	if err != nil {
		return err
	}
	public, err := net.Listen("tcp", s.public.Addr)
	if err != nil {
		_ = observations.Close()
		return err
	}
	public = &requestListener{Listener: public, clock: s.clock}
	s.mu.Lock()
	s.opened = true
	s.mu.Unlock()
	for _, listener := range []struct {
		server   *http.Server
		listener net.Listener
	}{{s.public, public}, {s.observations, observations}} {
		go func() {
			err := listener.server.Serve(listener.listener)
			if err != nil && !errors.Is(err, http.ErrServerClosed) {
				s.errors <- err
			}
		}()
	}
	s.logger.Info(StartedLine, "listen", public.Addr().String(), "metrics_listen", observations.Addr().String())
	go s.heartbeat()
	return nil
}

// Errors reports a listener that stopped unexpectedly; normal shutdown reports nothing.
func (s *Server) Errors() <-chan error { return s.errors }

func (s *Server) heartbeat() {
	defer close(s.heartbeatDone)
	timer := s.clock.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-s.stopHeartbeat:
			return
		case <-timer.C():
			s.logger.Info(HeartbeatLine)
			timer.Reset(5 * time.Second)
		}
	}
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	if r.ProtoMajor == 1 {
		if conn, ok := r.Context().Value(firstByteKey{}).(*requestConnection); ok {
			conn.handling()
		}
	}
	switch r.URL.Path {
	case "/healthz", "/readyz":
		s.serveHealth(w, r)
		return
	}
	s.mu.RLock()
	handler := s.handler
	s.mu.RUnlock()
	if handler == nil {
		http.Error(w, "waiting for NATS stores and processor durables", http.StatusServiceUnavailable)
		return
	}
	handler.ServeHTTP(w, r)
}

// recordServerRefusal records an answer net/http writes before any handler runs (requestConnection):
// through the refusal Ready installed, and before Ready, when no receiver counts yet, as a refusal
// line alone.
func (s *Server) recordServerRefusal(route delivery.Route, status int) {
	s.mu.RLock()
	refused := s.refusedByServer
	s.mu.RUnlock()
	if refused != nil {
		refused(route, status)
		return
	}
	reason, err := serverRefusal(status)
	s.logger.Warn(RefusedLine, "sender_id", "", "route", route, "hook", UnverifiedHook, "reason", reason, "error", err)
}

// Waiting names the dependency currently being opened without declaring readiness.
func (s *Server) Waiting(reason string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.stopping {
		s.health.Error = reason
	}
}

// Ready installs the routes only after startup checks succeed, with refusedByServer, which records
// each answer net/http writes before any handler runs (Receiver.RefusedByServer). A stop that won
// a race with boot cannot become ready again. connected is read without network I/O.
func (s *Server) Ready(handler http.Handler, refusedByServer func(delivery.Route, int), connected func() bool, drain func() error) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stopping {
		return false
	}
	s.drain = drain
	s.handler, s.refusedByServer, s.connected = handler, refusedByServer, connected
	s.health = listenerwire.Health{Status: listenerwire.HealthHealthy}
	return true
}

// HealthHandler serves the shared health wire contract and the metrics registry.
// Liveness includes starting and degraded states; readiness requires healthy.
func (s *Server) HealthHandler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/metrics", s.registry.Handler())
	mux.HandleFunc("/healthz", s.serveHealth)
	mux.HandleFunc("/readyz", s.serveHealth)
	return mux
}

func (s *Server) serveHealth(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.Header().Set("Allow", http.MethodGet)
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	s.mu.RLock()
	health, connected := s.health, s.connected
	s.mu.RUnlock()
	if health.Status == listenerwire.HealthHealthy && connected != nil && !connected() {
		health.Status = listenerwire.HealthDegraded
		health.Error = "required gate nats failing"
	}
	status := http.StatusOK
	if health.Status == listenerwire.HealthUnhealthy || (r.URL.Path == "/readyz" && health.Status != listenerwire.HealthHealthy) {
		status = http.StatusServiceUnavailable
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(health)
}

// Stop removes readiness, immediately drains HTTP then NATS, and closes observations last.
// serviceboot.Run enforces DrainLimit even if a dependency ignores its context.
func (s *Server) Stop(ctx context.Context) error {
	s.mu.Lock()
	s.stopping = true
	s.health = listenerwire.Health{Status: listenerwire.HealthDegraded, Error: "required gate accepting failing: receiver stopping"}
	opened := s.opened
	s.mu.Unlock()
	if err := s.public.Shutdown(ctx); err != nil {
		return err
	}
	s.mu.RLock()
	drain := s.drain
	s.mu.RUnlock()
	if drain != nil {
		if err := drain(); err != nil {
			return err
		}
	}
	if err := s.observations.Shutdown(ctx); err != nil {
		return err
	}
	if opened {
		close(s.stopHeartbeat)
		<-s.heartbeatDone
		s.logger.Info(StoppedLine)
	}
	return nil
}
