//go:build natslive

package logread

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestLiveReaderCancellationKeepsNextNumber(t *testing.T) {
	rig := newLiveRig(t)
	r := openReader(t, rig, 1)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	cancel()
	if _, err := r.Next(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled Next: %v", err)
	}
	rig.publish(t, 1)
	got, err := r.Next(testwait.Context(t))
	if err != nil || got.Seq != 1 {
		t.Fatalf("Next after canceled call: %+v %v", got, err)
	}
}

func TestLiveReaderCloseReleasesBlockedNext(t *testing.T) {
	rig := newLiveRig(t)
	r := openReader(t, rig, 1)
	requests, err := rig.conn.SubscribeSync("$JS.API.CONSUMER.MSG.NEXT.LOG.>")
	if err != nil {
		t.Fatal(err)
	}
	defer requests.Unsubscribe()
	if err := rig.conn.Flush(); err != nil {
		t.Fatal(err)
	}
	answered := make(chan error, 1)
	go func() { _, err := r.Next(testwait.Context(t)); answered <- err }()
	if _, err := requests.NextMsgWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	if err := r.Close(); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "blocked Next to end at Close", answered); !errors.Is(err, ErrClosed) {
		t.Fatalf("blocked Next after Close: %v", err)
	}
}
