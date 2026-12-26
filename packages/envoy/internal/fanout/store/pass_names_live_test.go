//go:build natslive

package store_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/testnats"
)

// A pass's names cover ENVOY_NOTIFICATIONS' newest message the stream still holds, after the
// stream's newest message has left while older ones remain, as damage that a server repairs takes
// the end of a stream. nats-server answers a read of the newest message on ">" from the stream's
// last sequence, which still names the message that left, so it answers "no message"; the rig's
// proxy answers each such read so. No real removal can run under a pass: ENVOY_NOTIFICATIONS denies
// deletes and purges for good once set, and refuses per-message TTLs (fanouttest.Stores), and a
// stream that allows a delete or a Nats-TTL leaves every validation record's claim unavailable
// (frontOnly), so no pass proves there; a delete made before the deny is followed by the pass's own
// takeover or proof write, its newest message. Owner A's first pass stores; a source lands; A's
// next pass, whose read on ">" answers no message, still writes, and its pass record covers that
// source: its sequence and the time the stream stored it.
func TestAPassCoversTheNewestMessageLeftAfterTheStreamsNewestLeft(t *testing.T) {
	w := startWorld(t)
	owner, _, proxy := w.acquire(t, 0, config(0, holderA))
	cipher := startCipher(t, "P01")
	cipher.dispatch.answer("P01", "acme/pub")
	a := authorityWriter(t, owner, cipher, store.AuthorityConfig{}, "P01")
	pass(t, a)
	left := w.publish(t, backfillTopic, bus.Stream)
	lastSeq := w.lastSeq(t)
	newest := proxy.NoMessageAnswers(t, fanouttest.MessageGet(bus.Stream), `"last_by_subj":"\u003e"`, testnats.UntilReleased)
	defer newest.Release()

	pass(t, a)
	fanouttest.RequireReplaced(t, "the pass's read of the newest message on >", newest)
	records := w.authorityRecords(t, lastSeq)
	if len(records) == 0 || records[len(records)-1].pass == nil {
		t.Fatalf("the pass stored %+v, want a pass record last", records)
	}
	covered := records[len(records)-1].pass
	stored := w.messageAt(t, bus.Stream, left)
	if stored == nil {
		t.Fatalf("%s holds no message at %d", bus.Stream, left)
	}
	if covered.CoveredSeq != left || !covered.CoveredAt.Equal(stored.Time) {
		t.Fatalf("the pass covers %d stored at %v, want %d stored at %v, the newest message %s holds", covered.CoveredSeq, covered.CoveredAt, left, stored.Time, bus.Stream)
	}
}
