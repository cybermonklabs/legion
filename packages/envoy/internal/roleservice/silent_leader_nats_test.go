//go:build unix

package roleservice

import (
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/rolelease"
)

func (r *natsSendRig) silenceLeases(t *testing.T, throughout bool) *atomic.Int32 {
	t.Helper()
	config := r.streams[0].CachedInfo().Config
	allow := func(direct bool) error {
		config.AllowDirect = direct
		_, err := r.js.UpdateStream(t.Context(), config)
		return err
	}
	if err := allow(false); err != nil {
		t.Fatal(err)
	}
	asked := new(atomic.Int32)
	silent, err := r.conn.Subscribe("$JS.API.DIRECT.GET.KV_"+rolelease.LeaseBucket, func(*nats.Msg) {
		if asked.Add(1) == 1 && !throughout {
			if err := allow(true); err != nil {
				t.Error(err)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = silent.Unsubscribe() })
	if err := r.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	return asked
}

func TestNATSSendAsksASilentLeaseReadAgainWithinItsSecond(t *testing.T) {
	for _, tc := range []struct {
		name       string
		throughout bool
		outcome    string
		copies     uint64
	}{
		{name: "one-silent-answer", outcome: "stored", copies: 1},
		{name: "silent-throughout", throughout: true, outcome: "unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newNATSSendRig(t)
			asked := r.silenceLeases(t, tc.throughout)
			began := time.Now()
			r.send(t, tc.outcome, "", tc.copies)
			took := time.Since(began)
			t.Logf("answered %s after %s", tc.outcome, took.Round(time.Millisecond))
			if took > 1500*time.Millisecond || tc.throughout && asked.Load() != 2 {
				t.Fatalf("the send took %s and asked for the lease %d times", took, asked.Load())
			}
			if record := r.held(t, r.key(t)); (record != nil) == tc.throughout {
				t.Fatalf("admission record=%+v", record)
			}
			if last := r.lastSequences(t); last[1] != tc.copies {
				t.Fatalf("the send stored %d copies, want %d", last[1], tc.copies)
			}
		})
	}
}
