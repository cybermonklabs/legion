package reader

import (
	"context"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/queue"
)

const renewEvery = queue.LeaseDuration / 3

type lease struct {
	ctx    context.Context
	cancel context.CancelFunc
	finish chan struct{}
	held   chan bool
}

func (r *Reader) startLease(ctx context.Context, item queue.Taken, taken time.Time) *lease {
	work, cancel := context.WithCancel(ctx)
	l := &lease{ctx: work, cancel: cancel, finish: make(chan struct{}), held: make(chan bool, 1)}
	expires := taken.Add(queue.LeaseDuration)
	if !r.config.Clock.Now().Before(expires) {
		cancel()
		l.held <- false
		return l
	}
	timer := r.config.Clock.NewTimerAt(taken.Add(renewEvery))
	go func() {
		defer timer.Stop()
		for {
			select {
			case <-l.finish:
				l.held <- r.config.Clock.Now().Add(operationTimeout).Before(expires)
				return
			case <-timer.C():
			}
			started := r.config.Clock.Now()
			if !started.Before(expires) {
				cancel()
				l.held <- false
				return
			}
			call, stop := context.WithTimeout(context.WithoutCancel(ctx), operationTimeout)
			err := item.Keep(call)
			stop()
			if err != nil || !r.config.Clock.Now().Before(expires) {
				cancel()
				l.held <- false
				return
			}
			expires = started.Add(queue.LeaseDuration)
			timer.ResetAt(started.Add(renewEvery))
		}
	}()
	return l
}

func (l *lease) stop() bool {
	close(l.finish)
	return <-l.held
}
