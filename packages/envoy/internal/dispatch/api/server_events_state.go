package api

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type serverEventState struct {
	horizonOnce     sync.Once
	eventHorizon    *events.Horizon
	horizonObserver sync.WaitGroup
	bootMark        chan struct{}
	eventMarks      events.EventMarks
}

func newEventStreamRelay(s *server, lifetime context.Context) *events.EventStreamRelay {
	deps := events.RelayDeps{
		Horizon:  s.horizon,
		Marks:    &s.eventMarks,
		BootMark: func() <-chan struct{} { return s.bootMark },
		ReadLog: func(ctx context.Context, after int64, afterAt time.Time, through int64, limit int) ([]model.Event, error) {
			return s.readEventsAfterIDOnLog(ctx, model.Actor{}, after, afterAt, through, limit)
		},
		Encode:       encodeLiveEvent,
		PageLimit:    maxEventReplay,
		Log:          s.log,
		ShuttingDown: errorf(apicode.ShuttingDown, "the server is shutting down"),
	}
	if s.deps.Store != nil {
		deps.Pool = s.deps.Store.Pool
	}
	return events.NewEventStreamRelay(deps, lifetime)
}

func (s *server) takeBootMark() {
	if s.deps.Store == nil || s.deps.Store.Pool == nil {
		return
	}
	s.bootMark = make(chan struct{})
	go func() {
		defer close(s.bootMark)
		mark, err := s.horizon().Mark(s.lifetime)
		if err != nil {
			if s.lifetime.Err() == nil {
				slog.Warn("dispatch: could not take the event log's boot mark; readers of the event log mark it themselves", "error", err)
			}
			return
		}
		s.eventMarks.SetBoot(mark)
	}()
}

func (s *server) horizon() *events.Horizon {
	s.horizonOnce.Do(func() {
		pool, err := s.deps.Store.Pool.Horizon()
		if err != nil && !errors.Is(err, store.ErrPoolClosed) {
			slog.Error("dispatch: could not open the event horizon's pool; the event log's live readers observe through the shared request pool, behind the API's requests, until the process restarts",
				"error", err)
		}
		if err == nil {
			s.eventHorizon = events.NewHorizon(pool)
		} else {
			s.eventHorizon = events.NewHorizon(s.deps.Store.Pool)
		}
		s.eventHorizon.PersistProven()
		s.eventHorizon.SetStallWarning(s.deps.HorizonStallAfter, s.deps.HorizonWarnEvery)
		s.eventHorizon.SetClock(s.deps.HorizonClock)
	})
	return s.eventHorizon
}
