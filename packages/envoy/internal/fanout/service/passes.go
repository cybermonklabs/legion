package service

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/logread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/oldlog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/fanout/state"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// passes runs the old-log pass of one slice beside its run, from begin to stop and again from the next begin.
// lost ends the run where the slice has to be taken over again.
type passes struct {
	ctx   context.Context
	slice int
	owner state.Owner
	state *kept
	pass  *oldlog.Pass
	lost  context.CancelCauseFunc

	running sync.WaitGroup
	turn    sync.Mutex
	stop    context.CancelFunc
}

func (p *passes) begin() {
	ctx, stop := context.WithCancel(p.ctx)
	p.stop = stop
	p.running.Go(func() {
		p.turn.Lock()
		defer p.turn.Unlock()
		p.run(ctx)
	})
}

func (p *passes) run(ctx context.Context) {
	for {
		err := p.pass.Run(ctx)
		if ctx.Err() != nil {
			return
		}
		if errors.Is(err, oldlog.ErrLogChanged) || errors.Is(err, logread.ErrSetBack) && p.anotherOwns(ctx) {
			p.lost(err)
			return
		}
		slog.WarnContext(ctx, "fanout: the reading of the old log for a slice starts again", "slice", p.slice, "error", err)
		select {
		case <-time.After(againAfter):
		case <-ctx.Done():
			return
		}
	}
}

func (p *passes) anotherOwns(ctx context.Context) bool {
	by, err := p.state.ReadOwner(ctx, p.slice)
	return (err == nil || errors.Is(err, nats.ErrKeyNotFound)) && by.Process != p.owner.Process
}

func (p *passes) join(session string, mark native.FanoutBehind, turn uint64) {
	if err := p.pass.Join(session, mark, turn); err != nil {
		slog.Error("fanout: a session that is behind gets no reading of the old log", "slice", p.slice, "session", session, "error", err)
	}
}
