// Package service is the shell of fan-out: it holds the connections to one or two sets of NATS servers,
// and a slice runs only while they have passed every check. README.md has its boundaries.
package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/fanout/followers"
	fanoutmetrics "github.com/sjawhar/envoy/internal/fanout/metrics"
	"github.com/sjawhar/envoy/internal/fanout/owner"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsversion"
)

// DrainLimit is how long a stop lasts at most, AnswerLimit of it included.
const DrainLimit = 25 * time.Second

const closeLimit = time.Second

var errNoSlices = errors.New("this build runs no slice, so it copies nothing")

// Service is one replica of fan-out. New makes it and Run runs it, once.
type Service struct {
	logger     *slog.Logger
	clock      clock.Clock
	registry   *metrics.Registry
	series     series
	values     *fanoutmetrics.Values
	token      natscred.TokenReader
	take       Take
	sets       []*servers
	places     *stores.Places
	newGate    func(connections ...func() *nats.Conn) *bus.HubGate
	rule       natsversion.HubRule
	draw       func() float64
	pace       owner.Config
	now        func() followers.Instant
	answerWait time.Duration
	quiet      int

	work, opening context.Context
	running       sync.WaitGroup
	idle          chan error
	stopping      atomic.Bool
	served        atomic.Bool

	slices sync.Mutex
	held   map[int]*holding

	mu        sync.Mutex
	process   *owner.Process
	storing   *Stores
	answering *answering
	refusals  map[string]error
}

// New is a replica that Run has not started. One without take claims no slice and is never ready.
func New(settings Values, logger *slog.Logger, c clock.Clock, take Take) *Service {
	s := &Service{
		logger: logger, clock: c, registry: metrics.New(), take: take,
		token:  natscred.ServiceFile(settings.TokenFile, tokenFileSetting),
		sets:   []*servers{{name: serversOfLog, urls: settings.LogURLs}},
		places: stores.NewPlaces(),
		newGate: func(connections ...func() *nats.Conn) *bus.HubGate {
			return bus.NewHubGate(natsversion.ServiceFanOut, connections...)
		},
		rule: natsversion.CurrentHubRule(), draw: rand.Float64, now: followers.Now, answerWait: answerWait, quiet: settings.QuietCopies,
		idle: make(chan error, 1), held: map[int]*holding{}, refusals: map[string]error{},
	}
	if len(settings.NativeURLs) != 0 {
		s.sets = append(s.sets, &servers{name: serversOfMailboxes, urls: settings.NativeURLs})
	}
	s.series, s.values = newSeries(s.registry, settings.QuietCopies), fanoutmetrics.New(s.registry, c)
	return s
}

// Run holds the connections and the slices until ctx ends, and then gives the slices back within
// DrainLimit. It returns an error where the process must end by itself, and where the stop left a slice
// that the next owner has to wait for.
func (s *Service) Run(ctx context.Context) error {
	work, end := context.WithCancel(context.WithoutCancel(ctx))
	defer end()
	opening, stopOpening := context.WithCancel(ctx)
	defer stopOpening()
	s.work, s.opening = work, opening
	s.running.Go(s.keepStoring)
	var idle error
	select {
	case <-ctx.Done():
	case idle = <-s.idle:
	}
	s.slices.Lock()
	s.stopping.Store(true)
	s.slices.Unlock()
	stopOpening()
	limit := s.clock.NewTimer(DrainLimit)
	defer limit.Stop()
	stopped := make(chan error, 1)
	go func() {
		err := s.release()
		end()
		s.running.Wait()
		stopped <- err
	}()
	select {
	case err := <-stopped:
		return errors.Join(idle, err)
	case <-limit.C():
		return errors.Join(idle, fmt.Errorf("the stop did not end within %s", DrainLimit))
	}
}

func (s *Service) release() error {
	process := s.present()
	if process == nil {
		return nil
	}
	ctx, cancel := s.clock.WithTimeout(s.work, DrainLimit-closeLimit)
	defer cancel()
	if err := process.Release(ctx); err != nil {
		return fmt.Errorf("give the slices back: %w", err)
	}
	return nil
}

func (s *Service) health() listenerwire.Health {
	if s.stopping.Load() {
		return listenerwire.Health{Status: listenerwire.HealthDegraded, Error: "stopping"}
	}
	err := s.Ready()
	if err == nil && s.take == nil {
		err = errNoSlices
	}
	if err == nil {
		err = s.unlisted()
	}
	if err == nil {
		s.served.Store(true)
		return listenerwire.Health{Status: listenerwire.HealthHealthy}
	}
	if s.served.Load() {
		return listenerwire.Health{Status: listenerwire.HealthDegraded, Error: err.Error()}
	}
	return listenerwire.Health{Status: listenerwire.HealthStarting, Error: err.Error()}
}

// Handler serves /healthz, /readyz and /metrics. /healthz answers 200 for as long as the process works,
// since a restart helps against no refusal of a server.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", s.registry.Handler())
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { writeHealth(w, http.StatusOK, s.health()) })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		health, status := s.health(), http.StatusOK
		if health.Status != listenerwire.HealthHealthy {
			status = http.StatusServiceUnavailable
		}
		writeHealth(w, status, health)
	})
	return mux
}

func writeHealth(w http.ResponseWriter, status int, health listenerwire.Health) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(health)
}
