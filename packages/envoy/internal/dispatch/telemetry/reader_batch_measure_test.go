package telemetry_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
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

var (
	measureID   = regexp.MustCompile(`("(?:id|run_id|event_id|number|firstSeq|seq)": ?)(\d+)`)
	measureUUID = regexp.MustCompile(`([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-)[0-9a-f]{12}`)
	measureKey  = regexp.MustCompile(`("dedupe_key": ?"legion-outbox:)\d+`)
)

type measureMix struct {
	ci, notifications [][]byte
}

func loadMix(t *testing.T) measureMix {
	t.Helper()
	read := func(name string) []byte {
		text, err := os.ReadFile(filepath.Join("testdata", "one-record", name))
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	pad := `"repository": { "description": "` + strings.Repeat("a repository's own fields, ", 260) + `",`
	var mix measureMix
	for _, name := range []string{"ci-job/01-queued.json", "ci-job/02-completed.json", "ci-run/01-requested.json", "ci-run/02-completed.json"} {
		text := strings.Replace(string(read(name)), `"repository": {`, pad, 1)
		if !strings.Contains(text, "own fields") {
			t.Fatalf("%s has no repository to pad", name)
		}
		mix.ci = append(mix.ci, []byte(text))
	}
	for _, name := range []string{"github-merge-state-copy/01-pull-request-opened.json", "github-delivery/01-default-branch-run.json", "daemon-state/01-three-events.json", "daemon-state/02-same-content-new-seq.json", "dispatch-event/01-issue-updated.json", "dispatch-record/02-step-started.json", "worker-events/01-every-kind.json"} {
		mix.notifications = append(mix.notifications, read(name))
	}
	return mix
}

func (m measureMix) message(t *testing.T, ci bool, i int) []telemetrytest.Message {
	t.Helper()
	from := m.notifications
	if ci {
		from = m.ci
	}
	text := string(from[i%len(from)])
	text = measureID.ReplaceAllStringFunc(text, func(found string) string {
		parts := measureID.FindStringSubmatch(found)
		n, err := strconv.Atoi(parts[2])
		if err != nil {
			t.Fatal(err)
		}
		return parts[1] + strconv.Itoa(n+100*i)
	})
	text = measureUUID.ReplaceAllString(text, fmt.Sprintf("${1}%012x", i))
	text = measureKey.ReplaceAllString(text, fmt.Sprintf("${1}%d", 1000+i))
	var p telemetrytest.Publish
	if err := json.Unmarshal([]byte(text), &p); err != nil {
		t.Fatal(err)
	}
	messages, err := p.Messages()
	if err != nil {
		t.Fatal(err)
	}
	return messages
}

var measureSeq int

// publishMix publishes n messages on each of the two streams.
func publishMix(t *testing.T, store *telemetrytest.Store, mix measureMix, n int) {
	t.Helper()
	for _, ci := range []bool{true, false} {
		for sent := 0; sent < n; {
			measureSeq++
			for _, message := range mix.message(t, ci, measureSeq) {
				if sent == n {
					break
				}
				if _, err := store.JS.PublishAsync(message.Subject, message.Data); err != nil {
					t.Fatal(err)
				}
				sent++
			}
		}
	}
	select {
	case <-store.JS.PublishAsyncComplete():
	case <-time.After(2 * time.Minute):
		t.Fatal("publishes not acknowledged")
	}
}

func batchConfig(t *testing.T, batching map[string]any) []byte {
	t.Helper()
	config := readerConfig(t)
	config["metrics"] = map[string]any{"json_api": map[string]any{}}
	config["output"].(map[string]any)["sql_insert"].(map[string]any)["batching"] = batching
	return marshalReaderConfig(t, config)
}

func storeNow(t *testing.T, store *telemetrytest.Store) string {
	t.Helper()
	return store.Query(t, telemetrytest.Admin, "SELECT now64(6, 'UTC')")
}

const measureInserts = `SELECT q.s AS s, q.ms AS ms, q.cpu AS cpu, w.n AS n, w.bytes AS bytes FROM
 (SELECT query_start_time_microseconds AS s, query_duration_ms AS ms, (ProfileEvents['UserTimeMicroseconds'] + ProfileEvents['SystemTimeMicroseconds']) / 1000 AS cpu, 1 AS one
    FROM system.query_log WHERE type = 'QueryFinish' AND query_kind = '%[2]s' AND has(tables, 'events.bus_in') AND query_start_time_microseconds >= toDateTime64('%[1]s', 6, 'UTC')) AS q
 ASOF RIGHT JOIN (SELECT toDateTime64(written_at, 6, 'UTC') AS at, count() AS n, sum(length(body)) AS bytes, 1 AS one FROM events.bus WHERE written_at >= toDateTime64('%[1]s', 3, 'UTC') GROUP BY written_at) AS w
 ON q.one = w.one AND w.at >= q.s`

func TestMeasureInsertBySize(t *testing.T) {
	store := migratedStore(t)
	mix := loadMix(t)
	t.Logf("cpus: %s; server %s; async_insert %s", os.Getenv("GOMAXPROCS"), store.Query(t, telemetrytest.Admin, "SELECT version()"), store.Query(t, telemetrytest.Admin, "SELECT getSetting('async_insert'), getSetting('parallel_view_processing'), getSetting('max_threads')"))
	running := true
	for round := range 2 {
		for _, size := range []int{1, 10, 50, 100, 200, 300, 500, 1000} {
			if running {
				store.StopReader(t)
				running = false
			}
			publishMix(t, store, mix, 5*size)
			began := storeNow(t, store)
			at := time.Now()
			store.StartReaderOn(t, batchConfig(t, map[string]any{"count": size, "period": "20s"}))
			running = true
			store.Settle(t)
			took := time.Since(at)
			if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS query_log"); err != nil {
				t.Fatal(err)
			}
			for _, kind := range []string{"Insert", "AsyncInsertFlush"} {
				t.Logf("MEASURE size round %d count %d kind %s settled %s: inserts, rows min/max, bytes p50, ms p50/p95/max, cpu ms p50 = %s", round, size, kind, took.Round(time.Millisecond),
					store.Query(t, telemetrytest.Admin, "SELECT count(), min(n), max(n), round(quantileExact(0.5)(bytes)), quantileExact(0.5)(ms), quantileExact(0.95)(ms), max(ms), round(quantileExact(0.5)(cpu)) FROM ("+fmt.Sprintf(measureInserts, began, kind)+") WHERE n >= "+strconv.Itoa(size)))
			}
		}
	}
	t.Logf("MEASURE kinds:\n%s", store.Query(t, telemetrytest.Admin, "SELECT query_kind, user, count(), round(avg(query_duration_ms)), max(read_rows), max(written_rows) FROM system.query_log WHERE type = 'QueryFinish' AND has(tables, 'events.bus_in') GROUP BY ALL"))
	t.Logf("MEASURE rows per table:\n%s", store.Query(t, telemetrytest.Admin, "SELECT table, sum(rows) FROM system.parts WHERE active AND database = 'events' GROUP BY table HAVING sum(rows) > 1000 ORDER BY 2 DESC"))
}

func TestMeasureDrain(t *testing.T) {
	const backlog, rate, steady = 10000, 63, 60 * time.Second
	type arm struct {
		name     string
		batching map[string]any
	}
	arms := []arm{
		{"100/100ms", map[string]any{"count": 100, "period": "100ms"}},
		{"500/2s", map[string]any{"count": 500, "period": "2s"}},
		{"500/5s", map[string]any{"count": 500, "period": "5s"}},
		{"500/10s", map[string]any{"count": 500, "period": "10s"}},
	}
	if only := os.Getenv("MEASURE_ARM"); only != "" {
		arms = slices.DeleteFunc(arms, func(a arm) bool { return a.name != only })
	}
	store := migratedStore(t)
	mix := loadMix(t)
	conn := testnats.Connect(t, store.NATSURL)
	t.Cleanup(conn.Close)
	store.CreateControlDatabase(t)
	admin := store.Client(telemetrytest.Admin)
	for _, statement := range []string{
		"CREATE TABLE control.slow (a UInt8) ENGINE = Null",
		"CREATE MATERIALIZED VIEW control.slow_mv TO control.slow DEFINER = CURRENT_USER SQL SECURITY DEFINER AS SELECT sleepEachRow(" + measureEnv("MEASURE_ROW_SECONDS", "0") + ") AS a FROM events.bus",
		"CREATE MATERIALIZED VIEW control.slow_insert_mv TO control.slow DEFINER = CURRENT_USER SQL SECURITY DEFINER AS SELECT sleep(" + measureEnv("MEASURE_INSERT_SECONDS", "0") + ") AS a FROM events.bus",
	} {
		if err := admin.Exec(t.Context(), statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	t.Cleanup(func() {
		for _, statement := range []string{"DROP VIEW IF EXISTS control.slow_mv SYNC", "DROP VIEW IF EXISTS control.slow_insert_mv SYNC", "DROP TABLE IF EXISTS control.slow SYNC"} {
			if err := admin.Exec(t.Context(), statement); err != nil {
				t.Logf("%s: %v", statement, err)
			}
		}
	})
	for _, arm := range arms {
		store.StopReader(t)
		publishMix(t, store, mix, backlog)
		var lock sync.Mutex
		acks := map[string][]time.Duration{}
		seen, err := conn.Subscribe("$JS.ACK.>", func(message *nats.Msg) {
			tokens := strings.Split(message.Subject, ".")
			if len(tokens) < 9 {
				return
			}
			if len(tokens) >= 12 {
				tokens = append([]string{"$JS", "ACK"}, tokens[4:]...)
			}
			at, err := strconv.ParseInt(tokens[7], 10, 64)
			if err != nil {
				return
			}
			lock.Lock()
			defer lock.Unlock()
			acks[tokens[2]] = append(acks[tokens[2]], time.Since(time.Unix(0, at)))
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
		report := func(phase, from string, took time.Duration, n int) {
			if err := admin.Exec(t.Context(), "SYSTEM FLUSH LOGS query_log"); err != nil {
				t.Fatal(err)
			}
			t.Logf("MEASURE drain %s %s: %d messages in %s = %.0f/s; inserts, one-row, full share, rows p50/mean, = %s", arm.name, phase, n, took.Round(time.Millisecond), float64(n)/took.Seconds(),
				store.Query(t, telemetrytest.Admin, "SELECT count(), countIf(n = 1), round(countIf(n >= "+fmt.Sprint(arm.batching["count"])+") / count(), 2), quantileExact(0.5)(n), round(avg(n)) FROM (SELECT count() AS n FROM events.bus WHERE written_at >= toDateTime64('"+from+"', 3, 'UTC') GROUP BY written_at)"))
			for _, kind := range []string{"Insert", "AsyncInsertFlush"} {
				t.Logf("MEASURE drain %s %s %s ms p50/p95/max = %s", arm.name, phase, kind, store.Query(t, telemetrytest.Admin,
					"SELECT quantileExact(0.5)(query_duration_ms), quantileExact(0.95)(query_duration_ms), max(query_duration_ms) FROM system.query_log WHERE type = 'QueryFinish' AND query_kind = '"+kind+"' AND has(tables, 'events.bus_in') AND query_start_time_microseconds >= toDateTime64('"+from+"', 6, 'UTC')"))
			}
			lock.Lock()
			defer lock.Unlock()
			for stream, waits := range acks {
				slices.Sort(waits)
				at := func(q float64) time.Duration {
					return waits[min(len(waits)-1, int(q*float64(len(waits))))].Round(10 * time.Millisecond)
				}
				t.Logf("MEASURE drain %s %s stream to acknowledged on %s: n %d p50 %s p95 %s p99 %s max %s", arm.name, phase, stream, len(waits), at(.5), at(.95), at(.99), waits[len(waits)-1].Round(10*time.Millisecond))
			}
			clear(acks)
		}
		began, at := storeNow(t, store), time.Now()
		store.StartReaderOn(t, batchConfig(t, arm.batching))
		store.Settle(t)
		report("backlog", began, time.Since(at), 2*backlog)

		for _, perSecond := range []int{rate, 2} {
			began, at = storeNow(t, store), time.Now()
			ticker := time.NewTicker(time.Second / time.Duration(perSecond))
			sent := 0
			for ; time.Since(at) < steady; <-ticker.C {
				measureSeq++
				message := mix.message(t, sent%2 == 0, measureSeq)[0]
				if _, err := store.JS.PublishAsync(message.Subject, message.Data); err != nil {
					t.Fatal(err)
				}
				sent++
			}
			ticker.Stop()
			store.Settle(t)
			report(fmt.Sprintf("steady %d/s", perSecond), began, time.Since(at), sent)
		}
		if err := seen.Unsubscribe(); err != nil {
			t.Fatal(err)
		}
		if n, err := seen.Dropped(); err == nil && n > 0 {
			t.Logf("dropped %d acks", n)
		}
	}
}

func measureEnv(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}
