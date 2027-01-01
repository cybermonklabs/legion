package telemetry_test

import (
	"fmt"
	"math/rand"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testnats"
)

type timedMessage struct {
	after time.Duration
	telemetrytest.Message
}

// windowLoad is the same for every arm: 45 messages a second, 96 in the third minute, on both
// streams in turn by chance, each at its own moment of the window.
func windowLoad(t *testing.T, mix measureMix, window time.Duration) []timedMessage {
	t.Helper()
	r := rand.New(rand.NewSource(7))
	var load []timedMessage
	for at, i := time.Duration(0), 1; ; i++ {
		rate := 45.0
		if at >= 2*time.Minute && at < 3*time.Minute {
			rate = 96
		}
		at += time.Duration(r.ExpFloat64() / rate * float64(time.Second))
		if at >= window {
			return load
		}
		load = append(load, timedMessage{at, mix.message(t, r.Float64() < 0.45, i)[0]})
	}
}

func TestMeasureWindow(t *testing.T)     { measureWindow(t, "0.20", "0.0022") }
func TestMeasureWindowSlow(t *testing.T) { measureWindow(t, "1.0", "0.0045") }

func measureWindow(t *testing.T, insertSeconds, rowSeconds string) {
	const window = 5 * time.Minute
	store := migratedStore(t)
	store.StopReader(t)
	load := windowLoad(t, loadMix(t), window)
	conn := testnats.Connect(t, store.NATSURL)
	t.Cleanup(conn.Close)
	store.CreateControlDatabase(t)
	admin := store.Client(telemetrytest.Admin)
	for _, statement := range []string{
		"CREATE TABLE control.slow (a UInt8) ENGINE = Null",
		"CREATE MATERIALIZED VIEW control.slow_mv TO control.slow DEFINER = CURRENT_USER SQL SECURITY DEFINER AS SELECT sleepEachRow(" + rowSeconds + ") AS a FROM events.bus",
		"CREATE MATERIALIZED VIEW control.slow_insert_mv TO control.slow DEFINER = CURRENT_USER SQL SECURITY DEFINER AS SELECT sleep(" + insertSeconds + ") AS a FROM events.bus",
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	for _, arm := range []struct {
		name     string
		batching map[string]any
	}{
		{"100/100ms", map[string]any{"count": 100, "period": "100ms"}},
		{"500/2s", map[string]any{"count": 500, "byte_size": 8 << 20, "period": "2s"}},
		{"500/5s", map[string]any{"count": 500, "byte_size": 8 << 20, "period": "5s"}},
	} {
		type key struct {
			stream string
			seq    uint64
		}
		var lock sync.Mutex
		acked := map[key]time.Time{}
		seen, err := conn.Subscribe("$JS.ACK.>", func(message *nats.Msg) {
			tokens := strings.Split(message.Subject, ".")
			if len(tokens) >= 12 {
				tokens = append([]string{"$JS", "ACK"}, tokens[4:]...)
			}
			if len(tokens) < 9 {
				return
			}
			seq, err := strconv.ParseUint(tokens[5], 10, 64)
			if err != nil || strings.HasPrefix(string(message.Data), "-NAK") {
				return
			}
			lock.Lock()
			defer lock.Unlock()
			if k := (key{tokens[2], seq}); acked[k].IsZero() {
				acked[k] = time.Now()
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := seen.SetPendingLimits(-1, -1); err != nil {
			t.Fatal(err)
		}
		if err := conn.Flush(); err != nil {
			t.Fatal(err)
		}
		store.StartReaderOn(t, batchConfig(t, arm.batching))
		began, start := storeNow(t, store), time.Now()
		sent := map[key]time.Time{}
		var late time.Duration
		for _, message := range load {
			time.Sleep(time.Until(start.Add(message.after)))
			late = max(late, time.Since(start.Add(message.after)))
			at := time.Now()
			ack, err := store.JS.Publish(message.Subject, message.Data)
			if err != nil {
				t.Fatal(err)
			}
			sent[key{ack.Stream, ack.Sequence}] = at
		}
		time.Sleep(time.Until(start.Add(window)))
		end := time.Now()
		lock.Lock()
		waits, waiting, oldest := map[string][]time.Duration{}, map[string]int{}, map[string]time.Duration{}
		for k, at := range sent {
			if done := acked[k]; !done.IsZero() && !done.After(end) {
				waits[k.stream] = append(waits[k.stream], done.Sub(at))
				continue
			}
			waiting[k.stream]++
			oldest[k.stream] = max(oldest[k.stream], end.Sub(at))
			waits[k.stream] = append(waits[k.stream], end.Sub(at))
		}
		lock.Unlock()
		t.Logf("MEASURE window %s: %d messages in %s, publisher at most %s late; inserts, one-row, rows p50, max = %s", arm.name, len(load), window, late.Round(time.Millisecond),
			store.Query(t, telemetrytest.Admin, "SELECT count(), countIf(n = 1), quantileExact(0.5)(n), max(n) FROM (SELECT count() AS n FROM events.bus WHERE written_at >= toDateTime64('"+began+"', 3, 'UTC') GROUP BY written_at)"))
		if err := admin.Exec(t.Context(), "SYSTEM FLUSH LOGS query_log"); err != nil {
			t.Fatal(err)
		}
		t.Logf("MEASURE window %s: insert ms by rows (from, n, p50, p95, max):\n%s", arm.name, store.Query(t, telemetrytest.Admin,
			"SELECT multiIf(n = 1, 1, n < 100, 2, n < 300, 100, n < 500, 300, 500) AS rows, count(), quantileExact(0.5)(ms), quantileExact(0.95)(ms), max(ms) FROM ("+fmt.Sprintf(measureInserts, began, "Insert")+") GROUP BY rows ORDER BY rows"))
		for _, stream := range []string{"ENVOY_NOTIFICATIONS", "ENVOY_CI_EVENTS"} {
			w := waits[stream]
			slices.Sort(w)
			if len(w) == 0 {
				continue
			}
			at := func(q float64) time.Duration {
				return w[min(len(w)-1, int(q*float64(len(w))))].Round(10 * time.Millisecond)
			}
			over := func(bound time.Duration) int { return len(w) - sortedUnder(w, bound) }
			t.Logf("MEASURE window %s %s: publish to acknowledged, those still waiting counted with their age: n %d, p50 %s p95 %s p99 %s max %s; over 10 s %d, over 30 s %d, over 60 s %d; waiting at the end %d, the oldest %s",
				arm.name, stream, len(w), at(.5), at(.95), at(.99), w[len(w)-1].Round(10*time.Millisecond), over(10*time.Second), over(30*time.Second), over(time.Minute), waiting[stream], oldest[stream].Round(100*time.Millisecond))
		}
		store.Settle(t)
		store.StopReader(t)
		if err := seen.Unsubscribe(); err != nil {
			t.Fatal(err)
		}
	}
}

func sortedUnder(sorted []time.Duration, bound time.Duration) int {
	n, _ := slices.BinarySearch(sorted, bound+1)
	return n
}
