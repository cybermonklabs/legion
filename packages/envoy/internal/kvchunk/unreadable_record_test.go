package kvchunk_test

import (
	"log/slog"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvchunk"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch"
	"github.com/cybermonklabs/legion/packages/envoy/internal/kvwatch/kvwatchtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type noRows struct{}

func (noRows) BeginRead(kvwatch.Read)            {}
func (noRows) Apply(kvwatch.Entry, kvwatch.Read) {}
func (noRows) CompleteRead(kvwatch.Read)         {}

func TestNoChunksAreCollectedBesideARecordThatTheLeaderCannotRead(t *testing.T) {
	t.Parallel()
	const bucket, damaged = "kvchunk_unreadable", "body-of-the-damaged-record"
	conn := kvwatchtest.StartDamagedBucket(t, bucket, damaged, [2]string{"whole.before", "body-before"}, [2]string{"damaged", damaged}, [2]string{"whole.after", "body-after"})
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	kv, err := bus.OpenKeyValue(testwait.Context(t), conn, js, bucket)
	if err != nil {
		t.Fatalf("open the bucket: %v", err)
	}
	log := slog.New(slog.DiscardHandler)
	for keys, want := range map[string]bool{">": false, "whole.*": true} {
		w := kvwatch.New("test cache", kv, noRows{}, kvwatch.WithKeys(keys), kvwatch.WithScanIdleTimeout(time.Second), kvwatch.WithLogger(log))
		t.Cleanup(w.Stop)
		w.Start()
		if err := w.WaitComplete(testwait.Context(t)); err != nil {
			t.Fatalf("the read of %s beside the damaged record: %v", keys, err)
		}
		if ready, err := kvchunk.CollectionReady(testwait.Context(t), w, 0, log); ready != want || err != nil {
			t.Errorf("where %s is watched, chunks may be collected: %v (%v), want %v", keys, ready, err, want)
		}
	}
}
