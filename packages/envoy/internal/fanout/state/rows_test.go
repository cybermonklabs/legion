package state

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

type slowResets struct {
	jetstream.JetStream
	began        time.Time
	leads, takes time.Duration
	open         atomic.Int64
}

func (s *slowResets) ResetConsumerToSequence(ctx context.Context, _, _ string, _ uint64) (*jetstream.ConsumerResetResponse, error) {
	if time.Since(s.began) >= s.leads {
		s.open.Add(1)
		defer s.open.Add(-1)
		select {
		case <-time.After(s.takes):
			return &jetstream.ConsumerResetResponse{}, nil
		case <-ctx.Done():
		}
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func TestAReaderIsSetBackOnceItHasALeaderAndNotUnderThePass(t *testing.T) {
	for name, c := range map[string]struct {
		leads, takes, within time.Duration
		want                 error
	}{
		"a leader after 2.5 seconds":            {leads: 2500 * time.Millisecond, within: 3 * time.Second},
		"a server that takes 1.5 for each":      {takes: 1500 * time.Millisecond, within: 2500 * time.Millisecond},
		"a server that takes 3.5 for each":      {takes: 3500 * time.Millisecond, within: 6500 * time.Millisecond},
		"a server that takes 4.5 for each":      {takes: 4500 * time.Millisecond, within: 8500 * time.Millisecond},
		"a server that answers at once":         {},
		"no leader within the limit of a reset": {leads: time.Hour, within: defaultReadWait, want: context.DeadlineExceeded},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				js := &slowResets{began: time.Now(), leads: c.leads, takes: c.takes}
				_, err := (&State{js: js, readWait: defaultReadWait}).setBack(t.Context(), "stream", "reader")
				if took := time.Since(js.began); !errors.Is(err, c.want) || took > c.within {
					t.Errorf("the reader was set back after %s with %v, want %v within %s", took, err, c.want, c.within)
				}
				if open := js.open.Load(); open != 0 {
					t.Errorf("%d more questions would still set the reader back, want none", open)
				}
			})
		})
	}
}
