package delivery

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const markOpenHeadsTimeout = 30 * time.Second

type openHeadMarks struct {
	pool    *store.Pool
	log     *slog.Logger
	durable string
	cancel  context.CancelFunc
	running sync.WaitGroup
}

func (m *openHeadMarks) start(ctx context.Context, hold *duty.Hold) {
	if hold == nil || ctx == nil {
		return
	}
	if m.cancel != nil {
		m.cancel()
	}
	marking, cancel := untilLost(ctx, hold)
	m.cancel = cancel
	m.running.Go(func() {
		defer cancel()
		m.run(marking)
	})
}

func (m *openHeadMarks) run(ctx context.Context) {
	backoff := duty.Backoff{First: recordWatchFirstRetry, Max: recordWatchLastRetry}
	for {
		began := time.Now()
		err := markOpenHeads(ctx, m.pool)
		if err == nil {
			m.log.Info("dispatch delivery: marked every issue with an open head after the bind", "durable", m.durable, "took", time.Since(began))
			return
		}
		if ctx.Err() != nil {
			return
		}
		wait := backoff.Next()
		m.log.Error("dispatch delivery: mark every issue with an open head after the bind; it tries again", "durable", m.durable, "retry_in", wait, "error", err)
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func markOpenHeads(ctx context.Context, pool *store.Pool) error {
	bounded, cancel := context.WithTimeout(ctx, markOpenHeadsTimeout)
	defer cancel()
	return cievents.MarkOpenHeadsOwed(bounded, pool)
}

func untilLost(ctx context.Context, hold *duty.Hold) (context.Context, context.CancelFunc) {
	held, cancel := context.WithCancel(ctx)
	go func() {
		select {
		case <-hold.Lost():
			cancel()
		case <-held.Done():
		}
	}()
	return held, cancel
}
