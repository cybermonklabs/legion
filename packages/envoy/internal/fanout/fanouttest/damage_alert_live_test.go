//go:build natslive

package fanouttest_test

import (
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fanout/fanouttest"
	"github.com/sjawhar/envoy/internal/fanout/store"
)

// TestADamageAlertIsTheAlertThatNamesTheDamagedRecord reads records with the attributes fan-out's
// own logs carry: the alert of an owner that damage stops (store.Owner's stop at a
// store.DamagedError) and of a holder whose read of the damage finds it holding, which name the
// stream, its identity and the sequence; and the other Error records that name a stream, a key its
// stream's index lists that a read cannot load, a witnessed state chunk that a takeover reads
// again and a clock past half the skew bound. Only the first two are damage alerts, and the
// holder's Warn that names the damaged record is none.
func TestADamageAlertIsTheAlertThatNamesTheDamagedRecord(t *testing.T) {
	t.Parallel()
	unavailable := errorRecord("a key its stream's index lists answered no message again; the step that needs it stops and is taken again later",
		slog.String("stream", fanouttest.StateStream), slog.String("key", store.OwnerKey(0)), slog.Any("error", store.ErrKeyUnavailable))
	chunk := errorRecord("a witnessed state chunk is unavailable; the takeover lists and reads it again",
		slog.String("stream", fanouttest.StateStream), slog.Any("keys", []string{store.OwnerKey(0)}), slog.Any("error", store.ErrKeyUnavailable))
	skew := errorRecord("fan-out's clock is more than half the skew bound from a NATS server's",
		slog.String("stream", fanouttest.StateStream), slog.Duration("skew", 3*time.Minute), slog.Duration("bound", 5*time.Minute))
	stopped := errorRecord("a stored record of the partition's stream cannot be loaded, a candidate for the stream-damage entry; the owner holds its slot stopped at it and restores nothing",
		slog.Any("partition", uint32(0)), slog.String("stream", "ENVOY_NOTIFICATIONS"), slog.String("stream_id", "notifications-1"), slog.Uint64("seq", 7))
	holds := errorRecord("the damage the slot's owner key records still holds, a candidate for the stream-damage entry; the owner holds the slot stopped at it and restores nothing",
		slog.Any("partition", uint32(0)), slog.Uint64("term", 2), slog.String("stream", "ENVOY_NOTIFICATIONS"), slog.String("stream_id", "notifications-1"), slog.Uint64("seq", 7))
	held := slog.NewRecord(time.Now(), slog.LevelWarn, "the owner holds its slot in the phase damaged", 0)
	held.AddAttrs(slog.String("stream", "ENVOY_NOTIFICATIONS"), slog.String("stream_id", "notifications-1"), slog.Uint64("seq", 7))
	for _, row := range []struct {
		name    string
		records []slog.Record
		stream  string
		seq     uint64
		alerts  int
	}{
		{"the other alerts that name a stream", []slog.Record{unavailable, chunk, skew, held}, "", 0, 0},
		{"the owner's stop after another alert", []slog.Record{unavailable, chunk, stopped}, "ENVOY_NOTIFICATIONS", 7, 1},
		{"the stop and the holder's alert", []slog.Record{stopped, skew, holds}, "ENVOY_NOTIFICATIONS", 7, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			stream, seq, ok := fanouttest.DamageAlert(row.records)
			if ok != (row.stream != "") || stream != row.stream || seq != row.seq {
				t.Fatalf("DamageAlert answered %s at %d (alerted: %t), want %q at %d", stream, seq, ok, row.stream, row.seq)
			}
			if got := fanouttest.DamageAlerts(row.records); got != row.alerts {
				t.Fatalf("DamageAlerts counted %d, want %d", got, row.alerts)
			}
		})
	}
}

func errorRecord(message string, attrs ...slog.Attr) slog.Record {
	record := slog.NewRecord(time.Now(), slog.LevelError, message, 0)
	record.AddAttrs(attrs...)
	return record
}
