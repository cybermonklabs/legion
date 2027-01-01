//go:build testhooks

package kvwatch_test

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
)

func TestEndsWaitTakesAResultSentAsItsContextEnded(t *testing.T) {
	t.Parallel()
	ended, cancel := context.WithCancel(context.Background())
	cancel()
	for attempt := range 1000 {
		before := make(chan error, 1)
		before <- nil
		if _, taken := kvwatch.TakeWithinAfter(ended, before, nil); !taken {
			t.Fatalf("attempt %d: a result sent before the wait was not taken once its context had ended", attempt)
		}
		at := make(chan error, 1)
		if _, taken := kvwatch.TakeWithinAfter(ended, at, func() { at <- nil }); !taken {
			t.Fatalf("attempt %d: a result sent as the wait read its context as ended was not taken", attempt)
		}
	}
	if _, taken := kvwatch.TakeWithinAfter(ended, make(chan error, 1), nil); taken {
		t.Fatal("a wait whose context ended with no result said it had one")
	}
	closed := make(chan struct{})
	close(closed)
	if _, taken := kvwatch.TakeWithinAfter(ended, closed, nil); !taken {
		t.Fatal("a wait for a channel closed before its context ended said the channel was open")
	}
	live, stop := context.WithCancel(context.Background())
	defer stop()
	sent := make(chan error, 1)
	sent <- errors.New("the stop's own error")
	if err, taken := kvwatch.TakeWithinAfter(live, sent, nil); !taken || err == nil || err.Error() != "the stop's own error" {
		t.Fatalf("a wait under a live context read %v, %t; want the stop's own error", err, taken)
	}
}
