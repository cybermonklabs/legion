package telemetry_test

import (
	"context"
	"crypto/md5"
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

func TestMeasureDrain(t *testing.T) { compareDrain(t, 5*time.Minute, "0", "0", false) }

func TestMeasureDrainSlow(t *testing.T) {
	compareDrain(t, 10*time.Minute, "0.25", "0.0022", true)
}

// compareLog writes the line to stderr too, so that a passing run shows it.
func compareLog(t *testing.T, format string, args ...any) {
	t.Helper()
	t.Logf(format, args...)
	fmt.Fprintf(os.Stderr, format+"\n", args...)
}

type drainArm struct {
	name     string
	batching map[string]any
}

// compareDrain gives each reader the same messages from a store of its own: a backlog on both streams, then 45 messages a
// second for steady, whether the backlog is gone or not. Then it compares what events.bus holds with what was published.
func compareDrain(t *testing.T, steady time.Duration, insertSeconds, rowSeconds string, newFirst bool) {
	arms := []drainArm{
		{"old 100/100ms", map[string]any{"count": 100, "period": "100ms"}},
		{"new 500/8MiB/5s", map[string]any{"count": 500, "byte_size": 8388608, "period": "5s"}},
	}
	if newFirst {
		slices.Reverse(arms)
	}
	// Every message of GitHub gets a random id when it is built, so both arms publish the same built messages.
	mix, built := loadMix(t), map[string][]telemetrytest.Message{}
	message := func(t *testing.T, ci bool, seq int) []telemetrytest.Message {
		key := fmt.Sprint(ci, seq)
		if built[key] == nil {
			built[key] = mix.message(t, ci, seq)
		}
		return built[key]
	}
	held := map[string]map[string]int{}
	for _, arm := range arms {
		t.Run(strings.Fields(arm.name)[0], func(t *testing.T) { held[arm.name] = drainArmRun(t, arm, message, steady, insertSeconds, rowSeconds) })
	}
	only := func(a, b map[string]int) (n int) {
		for key := range a {
			if b[key] == 0 {
				n++
			}
		}
		return n
	}
	a, b := held[arms[0].name], held[arms[1].name]
	compareLog(t, "COMPARE published by both arms: %d and %d different messages, only in the first %d, only in the second %d", len(a), len(b), only(a, b), only(b, a))
	if len(a) == 0 || only(a, b)+only(b, a) != 0 {
		t.Error("the two arms did not get the same messages")
	}
}

func drainArmRun(t *testing.T, arm drainArm, message func(*testing.T, bool, int) []telemetrytest.Message, steady time.Duration, insertSeconds, rowSeconds string) map[string]int {
	const backlogCI, backlogNotifications, perSecond, late = 20000, 1500, 45, time.Minute
	store := migratedStore(t)
	store.StopReader(t)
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
	t.Cleanup(func() {
		for _, statement := range []string{"DROP VIEW IF EXISTS control.slow_mv SYNC", "DROP VIEW IF EXISTS control.slow_insert_mv SYNC", "DROP TABLE IF EXISTS control.slow SYNC"} {
			if err := admin.Exec(context.Background(), statement); err != nil {
				t.Logf("%s: %v", statement, err)
			}
		}
	})

	type sent struct {
		key    string
		at     time.Time
		future nats.PubAckFuture
	}
	var published []sent
	seq := 0
	publish := func(m telemetrytest.Message) {
		future, err := store.JS.PublishAsync(m.Subject, m.Data)
		if err != nil {
			t.Fatal(err)
		}
		published = append(published, sent{fmt.Sprintf("%s|%x", m.Subject, md5.Sum(m.Data)), time.Now(), future})
	}
	backlog := func(ci bool, n int) {
		for n > 0 {
			seq++
			for _, m := range message(t, ci, seq) {
				if n == 0 {
					break
				}
				publish(m)
				n--
			}
		}
	}
	complete := func() {
		select {
		case <-store.JS.PublishAsyncComplete():
		case <-time.After(2 * time.Minute):
			t.Fatal("publishes not acknowledged")
		}
	}

	type acked struct {
		at   time.Time
		wait time.Duration
	}
	var lock sync.Mutex
	acks, again, refused := map[string]map[string]acked{}, 0, 0
	seen, err := conn.Subscribe("$JS.ACK.>", func(ack *nats.Msg) {
		now, tokens := time.Now(), strings.Split(ack.Subject, ".")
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
		if body := string(ack.Data); body != "" && !strings.HasPrefix(body, "+ACK") {
			refused++
			return
		}
		if tokens[4] != "1" {
			again++
		}
		of := acks[tokens[2]]
		if of == nil {
			of = map[string]acked{}
			acks[tokens[2]] = of
		}
		if _, known := of[tokens[5]]; !known {
			of[tokens[5]] = acked{now, now.Sub(time.Unix(0, at))}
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

	backlog(true, backlogCI)
	backlog(false, backlogNotifications)
	complete()
	durables := map[string]string{"ENVOY_CI_EVENTS": "clickhouse-ci", "ENVOY_NOTIFICATIONS": "clickhouse-notifications"}
	waiting := func(stream string) (uint64, int) {
		info, err := store.JS.ConsumerInfo(stream, durables[stream])
		if err != nil {
			t.Fatal(err)
		}
		return info.NumPending, info.NumAckPending
	}
	for stream := range durables {
		pending, open := waiting(stream)
		compareLog(t, "COMPARE %s %s: waiting at the start %d, unacknowledged %d", arm.name, stream, pending, open)
	}

	began, start := storeNow(t, store), time.Now()
	store.StartReaderOn(t, batchConfig(t, arm.batching))
	empty := map[string]time.Duration{}
	var line []string
	ticker := time.NewTicker(time.Second / perSecond)
	defer ticker.Stop()
	for second := 0; time.Since(start) < steady; {
		<-ticker.C
		// The number of messages follows from the clock, so a slow machine sends the same ones, only later.
		for due := int(time.Since(start).Seconds() * perSecond); len(published)-backlogCI-backlogNotifications < min(due, int(steady.Seconds())*perSecond); {
			seq++
			publish(message(t, len(published)%9 < 5, seq)[0])
		}
		if now := int(time.Since(start).Seconds()); now > second {
			second = now
			for stream := range durables {
				pending, _ := waiting(stream)
				if _, known := empty[stream]; !known && pending == 0 {
					empty[stream] = time.Since(start)
				}
				if second%15 == 0 {
					line = append(line, fmt.Sprintf("%ds %s=%d", second, durables[stream][11:], pending))
				}
			}
		}
	}
	for len(published)-backlogCI-backlogNotifications < int(steady.Seconds())*perSecond {
		seq++
		publish(message(t, len(published)%9 < 5, seq)[0])
	}
	complete()
	sentAll := time.Since(start)
	store.Settle(t)
	settled := time.Since(start)
	compareLog(t, "COMPARE %s waiting: %s", arm.name, strings.Join(line, ", "))
	for stream := range durables {
		pending, open := waiting(stream)
		if _, known := empty[stream]; !known {
			empty[stream] = settled
		}
		compareLog(t, "COMPARE %s %s: queue empty for the first time after %s; at the end %d waiting, %d unacknowledged", arm.name, stream, empty[stream].Round(time.Second), pending, open)
		if pending != 0 || open != 0 {
			t.Errorf("%s %s did not empty its queue", arm.name, stream)
		}
	}
	compareLog(t, "COMPARE %s: last message sent after %s, everything stored after %s", arm.name, sentAll.Round(time.Second), settled.Round(time.Second))

	// What was published, by the stream that took it, without what the reader's mapping leaves out.
	want, at, perStream, left := map[string]int{}, map[string]time.Time{}, map[string]int{}, 0
	for _, s := range published {
		var stream string
		select {
		case ack := <-s.future.Ok():
			stream = ack.Stream
		case err := <-s.future.Err():
			t.Fatalf("a message was not stored in its stream: %v", err)
		case <-time.After(time.Minute):
			t.Fatal("a publish has no answer")
		}
		if strings.HasPrefix(s.key, "notifications.dispatch.agent.") || strings.HasPrefix(s.key, "notifications.github._._.merge_state.") {
			left++
			continue
		}
		key := stream + "|" + s.key
		want[key]++
		at[key] = s.at
		perStream[stream]++
	}
	got, stored, raw := map[string]int{}, map[string]int{}, map[string][]time.Duration{}
	for _, row := range strings.Split(store.Query(t, telemetrytest.Admin, "SELECT stream, subject, lower(hex(MD5(body))), toUnixTimestamp64Milli(written_at) FROM events.bus WHERE written_at >= toDateTime64('"+began+"', 3, 'UTC') SETTINGS max_threads = 1, max_block_size = 256"), "\n") {
		cell := strings.Split(row, "\t")
		if len(cell) != 4 {
			t.Fatalf("a row of events.bus has %d cells: %q", len(cell), row)
		}
		key := cell[0] + "|" + cell[1] + "|" + cell[2]
		got[key]++
		stored[cell[0]]++
		if milli, err := strconv.ParseInt(cell[3], 10, 64); err == nil && got[key] == 1 && !at[key].IsZero() {
			raw[cell[0]] = append(raw[cell[0]], time.UnixMilli(milli).Sub(at[key]))
		}
	}
	lost, repeated, unknown, example := map[string]int{}, map[string]int{}, 0, map[string]int{}
	for key, n := range want {
		stream, rest, _ := strings.Cut(key, "|")
		if d := n - got[key]; d > 0 {
			lost[stream] += d
			subject, _, _ := strings.Cut(rest, "|")
			example[subject] += d
		} else if d < 0 {
			repeated[stream] -= d
		}
	}
	for key := range got {
		if want[key] == 0 {
			unknown++
		}
	}
	lock.Lock()
	defer lock.Unlock()
	quantiles := func(waits []time.Duration) string {
		if len(waits) == 0 {
			return "none"
		}
		slices.Sort(waits)
		over, of := 0, func(q float64) time.Duration {
			return waits[min(len(waits)-1, int(q*float64(len(waits))))].Round(10 * time.Millisecond)
		}
		for _, wait := range waits {
			if wait > late {
				over++
			}
		}
		return fmt.Sprintf("n %d, p50 %s, p99 %s, longest %s, over 60 s %d", len(waits), of(.5), of(.99), waits[len(waits)-1].Round(10*time.Millisecond), over)
	}
	for stream := range durables {
		var waits, steadyWaits []time.Duration
		untilEmpty := 0
		for _, ack := range acks[stream] {
			waits = append(waits, ack.wait)
			if ack.at.Add(-ack.wait).After(start) {
				steadyWaits = append(steadyWaits, ack.wait)
			}
			if ack.at.Sub(start) <= empty[stream] {
				untilEmpty++
			}
		}
		compareLog(t, "COMPARE %s %s: published %d, stored %d, lost %d, repeated %d", arm.name, stream, perStream[stream], stored[stream], lost[stream], repeated[stream])
		compareLog(t, "COMPARE %s %s: %.0f messages a second until its queue was empty", arm.name, stream, float64(untilEmpty)/empty[stream].Seconds())
		compareLog(t, "COMPARE %s %s, accepted by the stream to acknowledged: all %s | sent after the reader's start: %s", arm.name, stream, quantiles(waits), quantiles(steadyWaits))
		compareLog(t, "COMPARE %s %s, published to events.bus.written_at: %s", arm.name, stream, quantiles(raw[stream]))
		if lost[stream] != 0 || repeated[stream] != 0 {
			t.Errorf("%s %s lost %d and repeated %d", arm.name, stream, lost[stream], repeated[stream])
		}
	}
	if unknown != 0 {
		t.Errorf("%s: events.bus holds %d messages that nobody published", arm.name, unknown)
	}
	compareLog(t, "COMPARE %s: left out by the reader's mapping %d, lost by subject %v, delivered again %d, refused %d", arm.name, left, example, again, refused)
	if err := admin.Exec(t.Context(), "SYSTEM FLUSH LOGS query_log"); err != nil {
		t.Fatal(err)
	}
	compareLog(t, "COMPARE %s: inserts, of one row, rows p50, rows mean = %s", arm.name, store.Query(t, telemetrytest.Admin,
		"SELECT count(), countIf(n = 1), quantileExact(0.5)(n), round(avg(n)) FROM (SELECT count() AS n FROM events.bus WHERE written_at >= toDateTime64('"+began+"', 3, 'UTC') GROUP BY written_at)"))
	compareLog(t, "COMPARE %s: inserts in ms, p50, p95, longest = %s", arm.name, store.Query(t, telemetrytest.Admin,
		"SELECT quantileExact(0.5)(query_duration_ms), quantileExact(0.95)(query_duration_ms), max(query_duration_ms) FROM system.query_log WHERE type = 'QueryFinish' AND query_kind = 'AsyncInsertFlush' AND has(tables, 'events.bus_in') AND query_start_time_microseconds >= toDateTime64('"+began+"', 6, 'UTC')"))
	if err := seen.Unsubscribe(); err != nil {
		t.Fatal(err)
	}
	return want
}
