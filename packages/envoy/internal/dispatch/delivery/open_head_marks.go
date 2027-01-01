package delivery

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

const (
	markOpenHeadsTimeout    = 30 * time.Second
	markOpenHeadsFirstRetry = time.Second
	markOpenHeadsLastRetry  = 30 * time.Second
)

func markOpenHeadsBackoff() *duty.Backoff {
	return &duty.Backoff{First: markOpenHeadsFirstRetry, Max: markOpenHeadsLastRetry}
}

type openHeadMarks struct {
	pool    *store.Pool
	log     *slog.Logger
	intake  string
	cancel  context.CancelFunc
	running sync.WaitGroup
}

func (m *openHeadMarks) start(ctx context.Context, hold *duty.Hold) {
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
	backoff := markOpenHeadsBackoff()
	for {
		began := time.Now()
		err := markOpenHeads(ctx, m.pool)
		if err == nil {
			m.log.Info(m.intake+": marked every issue with an open head after the bind", "took", time.Since(began))
			return
		}
		if ctx.Err() != nil {
			return
		}
		wait := backoff.Next()
		m.log.Error(m.intake+": mark every issue with an open head after the bind; it tries again", "retry_in", wait, "error", err)
		if clock.Real().Sleep(ctx, wait) != nil {
			return
		}
	}
}

func markOpenHeads(ctx context.Context, pool *store.Pool) error {
	bounded, cancel := context.WithTimeout(ctx, markOpenHeadsTimeout)
	defer cancel()
	return cievents.MarkOpenHeadsOwed(bounded, pool)
}
