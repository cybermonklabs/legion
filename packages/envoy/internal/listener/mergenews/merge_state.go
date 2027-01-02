// Package mergenews tells each session that follows a pull request when its merge state changes. It
// finds the followers in the session lists of the log, under the current name of a repository and under
// each former one.
package mergenews

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/mergestate"
)

// State takes the webhooks' merge events before its store is open, so that the webhook routes need not
// wait for the store.
type State struct {
	listener       atomic.Pointer[mergestate.Listener]
	opened         chan struct{}
	requireDurable bool
}

// New returns a State whose store is not open. With requireDurable it refuses, until the store is open,
// an event that it would lose, for a caller that brings a refused event again.
func New(requireDurable bool) *State {
	return &State{opened: make(chan struct{}), requireDurable: requireDurable}
}

// Observe takes the body of a GitHub event. It keeps nothing of an event before the store is open.
func (s *State) Observe(ctx context.Context, event string, body map[string]any) error {
	if listener := s.listener.Load(); listener != nil {
		return listener.Observe(ctx, event, body)
	}
	if s.requireDurable && (event == "push" || event == "pull_request") {
		return errors.New("merge-state store is not open")
	}
	return nil
}

// Config is what Start needs. With Forms each copy is stored on the merge-state form of its session, and
// not on the session's own subject.
type Config struct {
	Client    *bus.Client
	Follows   *Follows
	Publisher mergestate.Publisher
	Forms     bool
	Replicas  int
	Logger    *slog.Logger
}

// Start opens the store, however long that takes, and then refreshes, publishes and scans until passes
// ends. Until pushes ends it also works off the pushes to base branches, and then once more, so pushes
// has to end after the last webhook. Each returned channel closes when its loop has ended.
func (s *State) Start(passes, pushes context.Context, config Config) []<-chan struct{} {
	listener := &mergestate.Listener{
		Bucket:      &mergestate.Bound{Client: config.Client, Log: config.Logger},
		Subscribers: config.Follows,
		Publisher:   config.Publisher,
		Client:      config.Client,
		Log:         config.Logger,
	}
	if config.Forms {
		listener.Forms = config.Client
	}
	run := func(work func()) <-chan struct{} {
		done := make(chan struct{})
		go func() {
			defer close(done)
			work()
		}()
		return done
	}
	return []<-chan struct{}{
		run(func() {
			s.open(passes, listener, func(ctx context.Context) error { return mergestate.Open(ctx, config.Client, config.Replicas) }, config.Logger)
		}),
		s.startPushes(pushes, config.Client),
		run(func() { s.run(passes, config.Logger) }),
	}
}

func (s *State) open(ctx context.Context, listener *mergestate.Listener, open func(context.Context) error, logger *slog.Logger) {
	defer close(s.opened)
	if retryMergeState(ctx, open, logger) {
		s.listener.Store(listener)
	}
}

func (s *State) startPushes(ctx context.Context, client mergestate.Watched) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-s.opened
		listener := s.listener.Load()
		if listener == nil {
			return
		}
		watching, stopWatching := context.WithCancel(context.WithoutCancel(ctx))
		watched := make(chan struct{})
		go func() {
			defer close(watched)
			listener.WatchPushes(watching, client)
		}()
		listener.RunPushes(ctx)
		stopWatching()
		<-watched
	}()
	return done
}

func (s *State) run(ctx context.Context, logger *slog.Logger) {
	select {
	case <-ctx.Done():
		return
	case <-s.opened:
	}
	listener := s.listener.Load()
	if listener == nil {
		return
	}
	if retryMergeState(ctx, listener.RefreshSubscribed, logger) {
		logger.Info("listener merge state ready")
		listener.Run(ctx)
	}
}

func retryMergeState(ctx context.Context, attempt func(context.Context) error, logger *slog.Logger) bool {
	delay := time.Second
	for ctx.Err() == nil {
		err := attempt(ctx)
		if err == nil {
			return true
		}
		if ctx.Err() == nil {
			logger.Warn("merge-state store unavailable; existing webhooks remain open", "error", err, "retry_after", delay)
		}
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
		delay = min(2*delay, time.Minute)
	}
	return false
}
