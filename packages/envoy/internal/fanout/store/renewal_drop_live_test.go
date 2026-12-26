//go:build natslive

package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// A renewal whose write the liveness stream drops with no answer, as its old leader does at a
// leader change, costs the owner at most half of its renewal interval: its read at the leader then
// finds its last renewal, and its next renewal lands, both within the bucket's age. The bucket's age
// is 3.5 s and owner A renews each second (fanouttest.Options.LivenessEvery); once A has renewed,
// the proxy drops A's next renewal write on its way. A keeps its key and its partition: it does not
// stop, and its key holds a renewal of A's term stored after the drop.
func TestARenewalTheLeaderDropsKeepsTheKeyAcrossTheNextRenewal(t *testing.T) {
	options := fanouttest.Options{LivenessAge: 3500 * time.Millisecond}
	w := startWorldOf(t, options)
	const p = 1
	cfg := config(p, holderA)
	cfg.LivenessEvery = options.LivenessEvery()
	a, _, proxy := w.acquire(t, 0, cfg)
	ctx, cancel := context.WithCancel(context.Background())
	ran := make(chan error, 1)
	go func() { ran <- a.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		<-ran
	})
	key := store.LivenessKey(p)
	renewal := func() (uint64, time.Time, bool) {
		msg, err := w.ops.Leader(fanouttest.LivenessStream).LastBySubject(testnats.Context(t), fanouttest.LivenessStream, fanouttest.LivenessSubject(key))
		if err != nil {
			return 0, time.Time{}, false
		}
		value, err := listenerwire.DecodeFanout[listenerwire.FanoutLiveness](msg.Data)
		return msg.Sequence, msg.Time, err == nil && value.Holder == holderA && value.Term == a.Term()
	}
	before := testwait.Until(t, "A's first renewal", func() (uint64, bool) {
		seq, _, ok := renewal()
		return seq, ok
	})

	dropped := proxy.Withhold(fanouttest.LivenessSubject(key), "")
	t.Cleanup(dropped.Release)
	testwait.Receive(t, "A's next renewal write, on its way", dropped.Held())
	dropped.Drop()
	at := time.Now()
	testwait.Until(t, "a renewal of A's stored after the dropped one", func() (string, bool) {
		if err := a.Err(); err != nil {
			t.Fatalf("A stopped after its renewal write was dropped: %v", err)
		}
		seq, stored, ok := renewal()
		return stored.Format(time.RFC3339Nano), ok && seq > before && stored.After(at)
	})
	if err := a.Err(); err != nil {
		t.Fatalf("A stopped: %v", err)
	}
}
