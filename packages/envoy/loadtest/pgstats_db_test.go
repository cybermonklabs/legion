package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestPGStatsReadsIOAndRelationSizesFromARealServer: on the test server, the catalogue names the
// bytes column pg_stat_io gives, pg_stat_io's read answers the client backends' rows, and the
// size read answers a table and its index by name, schema-qualified or not, and nothing for a
// relation the database does not hold.
func TestPGStatsReadsIOAndRelationSizesFromARealServer(t *testing.T) {
	admin := shapeTestAdmin(t)
	ctx := context.Background()
	dsn := testdb.DatabaseOn(t, admin, "", "pgstats_test")
	db, err := openPGStats(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	conn := db.(*pgxStatsDB).conn
	if _, err := conn.Exec(ctx, `create table hot (id bigint primary key, body text);
		insert into hot select g, repeat('x', 200) from generate_series(1, 2000) g`); err != nil {
		t.Fatal(err)
	}
	var heapBytes, indexBytes int64
	if err := conn.QueryRow(ctx, `select pg_relation_size('hot'), pg_relation_size('hot_pkey')`).Scan(&heapBytes, &indexBytes); err != nil {
		t.Fatal(err)
	}
	sizes, err := db.relationSizes(ctx, []string{"public.hot", "hot_pkey", "absent"})
	if err != nil {
		t.Fatalf("relationSizes: %v", err)
	}
	if len(sizes) != 3 || sizes[0].Name != "public.hot" || sizes[1].Name != "hot_pkey" || sizes[2].Name != "absent" {
		t.Fatalf("the sizes are %+v, want one answer for each name, in order", sizes)
	}
	if sizes[0].Bytes == nil || *sizes[0].Bytes != heapBytes || sizes[0].TotalBytes == nil || *sizes[0].TotalBytes < heapBytes+indexBytes {
		t.Errorf("hot is %v bytes, %v in total; want %d and at least its index's %d more", shown(sizes[0].Bytes), shown(sizes[0].TotalBytes), heapBytes, indexBytes)
	}
	if sizes[1].Bytes == nil || *sizes[1].Bytes != indexBytes {
		t.Errorf("hot_pkey is %v bytes, want %d", shown(sizes[1].Bytes), indexBytes)
	}
	if sizes[2].Bytes != nil || sizes[2].TotalBytes != nil {
		t.Errorf("a relation the database does not hold has sizes %v and %v, want none", shown(sizes[2].Bytes), shown(sizes[2].TotalBytes))
	}

	var major int
	if err := conn.QueryRow(ctx, `select current_setting('server_version_num')::int / 10000`).Scan(&major); err != nil {
		t.Fatal(err)
	}
	cols, err := db.relationColumns(ctx, "pg_stat_io")
	if err != nil {
		t.Fatal(err)
	}
	source := pgIOBytesSource(cols)
	if want := map[bool]string{true: "read_bytes", false: "op_bytes"}[major >= 18]; source != want {
		t.Errorf("pg_stat_io of Postgres %d gives bytes from %q, want %q", major, source, want)
	}
	rows, err := db.statIO(ctx, source)
	if err != nil {
		t.Fatalf("statIO: %v", err)
	}
	if !slices.ContainsFunc(rows, func(r pgIOReading) bool {
		return r.BackendType == "client backend" && r.Object == "relation" && r.Context == "normal" && r.ReadBytes != nil
	}) {
		t.Errorf("pg_stat_io answered %+v, want the client backends' relation reads with their bytes", rows)
	}
	if _, err := db.ioTiming(ctx); err != nil {
		t.Errorf("ioTiming: %v", err)
	}
	exts, err := db.extensions(ctx)
	if err != nil || !slices.ContainsFunc(exts, func(e pgExtension) bool { return e.Name == "plpgsql" && e.Version != "" }) {
		t.Errorf("extensions answered %+v (%v), want plpgsql with its version", exts, err)
	}
	var setting int64
	if err := conn.QueryRow(ctx, `select setting::bigint * current_setting('block_size')::bigint from pg_settings where name = 'shared_buffers'`).Scan(&setting); err != nil {
		t.Fatal(err)
	}
	if buffers, err := db.sharedBuffers(ctx); err != nil || buffers != setting {
		t.Errorf("sharedBuffers answered %d (%v), want shared_buffers' %d bytes", buffers, err, setting)
	}
	if s, err := db.activity(ctx); err != nil || s.Waiting == nil || s.At.IsZero() || s.Sending != 0 {
		t.Errorf("activity answered %+v (%v), want a sample with its waits and no backend that sends", s, err)
	}
}

// TestPGStatsCountsABackendThatWaitsToSend: a client that stops reading leaves its backend active in
// ClientWrite, which the sample counts apart from the other waits on a client.
func TestPGStatsCountsABackendThatWaitsToSend(t *testing.T) {
	admin := shapeTestAdmin(t)
	ctx, cancel := context.WithCancel(context.Background())
	dsn := testdb.DatabaseOn(t, admin, "", "pgstats_sending_test")
	db, err := openPGStats(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	reader, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	unread, w := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = reader.PgConn().CopyTo(ctx, w, `copy (select repeat('x', 1000000) from generate_series(1, 200)) to stdout`)
	}()
	defer func() {
		cancel()
		_ = unread.Close()
		<-done
		_ = reader.Close(context.Background())
	}()
	testwait.Eventually(t, "a backend that waits to send", func() bool {
		s, err := db.activity(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return s.Sending == 1 && s.Active == 1 && s.Waiting["Client"] == 1
	})
}

// TestPGStatsLeavesEachConnectionOfTheWatcherOutOfTheActiveBackends: the watcher's lock read and its
// count of the queue run in the same second as a sample, so a sample that leaves out its own backend
// alone counts them as the servers' load.
func TestPGStatsLeavesEachConnectionOfTheWatcherOutOfTheActiveBackends(t *testing.T) {
	ctx := t.Context()
	dsn := testdb.DatabaseOn(t, shapeTestAdmin(t), "", "pgactivity_test")
	db, err := openPGStats(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	watcher, err := openPGStats(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	server, err := connectAs(ctx, dsn, "example-server")
	if err != nil {
		t.Fatal(err)
	}
	sleeping, wake := context.WithCancel(ctx)
	var sleepers sync.WaitGroup
	for _, conn := range []*pgx.Conn{watcher.(*pgxStatsDB).conn, server} {
		sleepers.Go(func() {
			_, _ = conn.Exec(sleeping, "select pg_sleep(3600)")
			_ = conn.Close(context.Background())
		})
	}
	defer sleepers.Wait()
	defer wake()
	testwait.Eventually(t, "both backends to sleep", func() bool {
		var n int
		if err := db.(*pgxStatsDB).conn.QueryRow(ctx, "select count(*)::int from pg_stat_activity where wait_event = 'PgSleep' and datname = current_database()").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n == 2
	})
	s, err := db.activity(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if s.Active != 1 || s.Waiting["Timeout"] != 1 {
		t.Errorf("the active backends are %+v, want the server's one alone", s)
	}
}

// TestPGStatsReadsTheLogAndItsCheckpoints: the server's log grows by what a table's rows write. The
// statements' own table stands in for the extension, which only a superuser may create.
func TestPGStatsReadsTheLogAndItsCheckpoints(t *testing.T) {
	ctx := t.Context()
	db, err := openPGStats(ctx, testdb.DatabaseOn(t, shapeTestAdmin(t), "", "pgwrites_test"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	conn := db.(*pgxStatsDB).conn
	var readings []pgWritesReading
	for _, statement := range []string{
		"create table pg_stat_statements (dbid oid, toplevel bool, wal_bytes numeric)",
		"create table logged as select repeat('x', 1000) from generate_series(1, 1000)",
		"create table parted (n int) partition by range (n)",
		"create table parted_low partition of parted for values from (0) to (10)",
		"create table parted_high partition of parted for values from (10) to (20)",
		"insert into parted select generate_series(0, 19)",
		"delete from parted where n in (3, 4, 15)",
		"select pg_stat_force_next_flush()",
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
		r, err := db.writes(ctx)
		if err != nil {
			t.Fatal(err)
		}
		readings = append(readings, r)
	}
	if w := pgWritesBetween(&readings[0], &readings[1]); w.InstanceWALBytes < 1_000_000 || w.CheckpointsTimed < 0 || w.CheckpointsRequested < 0 {
		t.Errorf("a table of 1 MB gives %+v, want its bytes and no checkpoint taken back", w)
	}
	last := pgWritesBetween(&readings[0], &readings[len(readings)-1])
	if got, want := last.Tables["parted"], (pgTableWrites{Inserted: 20, Deleted: 3}); got != want {
		t.Errorf("a table in two partitions gives %+v, want %+v in its parent's name: %+v", got, want, last.Tables)
	}
}

// A server's version can lack a table or a column that the query names: that job alone is left out, by its name.
func TestLateJobsCountsWhatIsDueAndNamesAJobItCannotCount(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	for _, statement := range []string{
		`delete from delivery_changes`,
		`insert into delivery_changes (kind, at) values ('run', now() - interval '25 hours'), ('run', now() - interval '26 hours'), ('run', now())`,
		`delete from embeddings_write_counts`,
		`insert into embeddings_write_counts (class, n, at) select 'insert', 1, date_trunc('hour', now(), 'UTC') - interval '5 hours' from generate_series(1, 3)`,
		`drop table merge_window_label_writes cascade`,
		`alter table kept_delivery_expiries drop column recorded_at cascade`,
	} {
		if _, err := pool.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	if err := lateJobsCommand([]string{"-dsn-file", serverNetworkTestDSN(t, pool.Config().ConnString())}, &out); err != nil {
		t.Fatal(err)
	}
	var got lateJobsCount
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	for _, want := range []lateJob{{"delivery_changes", 2, 3}, {"embeddings_write_counts, fold", 3, 3}, {"request_keys", 0, 0}} {
		if !slices.Contains(got.Jobs, want) {
			t.Errorf("late-jobs printed %s, want it to hold %+v", &out, want)
		}
	}
	if len(got.Jobs) != 22 || len(got.LeftOut) != 2 || !strings.Contains(got.LeftOut["merge_window_label_writes"], "does not exist") ||
		!strings.Contains(got.LeftOut["kept_delivery_expiries"], "recorded_at") {
		t.Errorf("late-jobs counted %d jobs and left out %v, want the other 22 counted and these two named with the server's message", len(got.Jobs), got.LeftOut)
	}
}

func TestKeywordPartsReadsThePartsOfEachIndexAndItsFile(t *testing.T) {
	t.Parallel()
	const index = "search_items_bm25_comment"
	pool := storetest.Open(t).Pool
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`alter index ` + index + ` set (compaction = 'manual')`)
	for _, id := range []string{"one", "two", "three"} {
		exec(`insert into search_items (kind, id, written_at, node_kind, node_id, text, search)
			values ('comment', $1, now(), 'comment', $1, 'a part', to_tsvector('english', 'a part'))`, id)
		exec(`select bm25_spill_index('` + index + `')`)
	}
	var size int64
	if err := pool.QueryRow(t.Context(), `select pg_relation_size('`+index+`')`).Scan(&size); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := keywordPartsCommand([]string{"-dsn-file", serverNetworkTestDSN(t, pool.Config().ConnString())}, &out); err != nil {
		t.Fatal(err)
	}
	var got keywordParts
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(got.Indexes, func(p keywordIndexParts) bool { return p.Index == index })
	if i < 0 || len(got.Indexes) < 2 || got.Indexes[i].Levels[0] != 3 || sumOf(got.Indexes[i].Levels) != 3 || got.Indexes[i].FileBytes != size {
		t.Errorf("keyword-parts printed %s, want each index, and %s with 3 parts at level 0 in a file of %d bytes", &out, index, size)
	}
}

func TestSearchRecordsOfAWindowHoldTimesAndOutcomesWithNoWordsOrCaller(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 20, 7, 0, 0, 0, time.UTC)
	for i, when := range []time.Time{at.Add(-time.Second), at, at.Add(time.Hour)} {
		if _, err := database.Pool.Exec(ctx, `insert into search_records (id, searched_at, source, caller_kind, caller_id, client, words, words_cut, filters,
			keywords_only, page_limit, page_offset, broadened, shape, result_kinds, result_ids, steps, total_us, embed_us, status, http_status, pipeline_version,
			degraded, degraded_cause)
			values (gen_random_uuid(), $1, '/api/v1/search', 'user', 'secret-caller', 'secret-client', '"secret words" OR "INFRA-1" OR "one" or', false, '{"q": "secret filter"}',
			false, 20, 0, true, 'words', '{issue}', '{secret-hit}', '[{"name": "embed", "us": 42000, "outcome": "ok", "calls": [{"deployment": "secret-deployment"}]}, {"name": "bm25_read", "us": 9000, "outcome": "ok"}, {"name": "statement_helpers", "us": 66678, "outcome": "ok", "helpers": {"asked": 4, "opened": 3}}]',
			$2, 42000, 'ok', 200, 'v1', 'meaning_partial', 'graph_cold')`, when, 81000+i); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	want := []string{"2026-12-20T07:00:00Z", "/api/v1/search", "words", "ok", "200", "", "81001", "42000", "embed 42000 ok;bm25_read 9000 ok;statement_helpers 66678 ok asked=4 opened=3", "ok", "", "", "false", "meaning_partial", "graph_cold", "3", "2", "true", "", "true"}
	check := func(schema string) {
		t.Helper()
		var got [][]string
		if err := (&pgxStatsDB{conn: conn.Conn()}).searchRecords(ctx, at, at.Add(time.Hour), func(r []string) error { got = append(got, r); return nil }); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || !slices.Equal(got[0], want) {
			t.Errorf("the window's search records are %q on %s, want one, %q", got, schema, want)
		}
	}
	check("the present schema")
	if _, err := database.Pool.Exec(ctx, "alter table search_records drop column degraded_cause, drop column degraded"); err != nil {
		t.Fatal(err)
	}
	want[slices.Index(searchRecordsColumns, "degraded")], want[slices.Index(searchRecordsColumns, "degraded_cause")] = "", ""
	check("the schema of a base build that keeps no mark")
}

// TestTheQueueCountPostsASecondAsMissedWhileTheCountBeforeRuns: the test holds
// search_items_queue's ACCESS EXCLUSIVE lock across the count of second 1, so that count waits on
// it; second 2 comes while it waits, and the sampler posts second 2 as missed and starts no count,
// so the server runs one count of the queue, not two. Once the holder commits, the waiting count
// ends with the rows the holder added, and second 3 counts again. A sampler that starts a count
// each second runs a second one beside the first, which fails on the busy connection, and one that
// queues it behind the first posts a count for second 2.
func TestTheQueueCountPostsASecondAsMissedWhileTheCountBeforeRuns(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	name := database.Pool.Config().ConnConfig.Database
	setQueueRows(t, database.Pool, 3)
	start := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	second := func(n int) time.Time { return start.Add(time.Duration(n) * time.Second) }
	fake := clocktest.New(start)
	sampler := &queueSampler{clock: fake}
	ended, logged := runQueueSampler(t, sampler, database.Pool.Config().ConnString(), start, second(3))
	awaitQueueSeconds(t, sampler, 1)

	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table search_items_queue in access exclusive mode`); err != nil {
		t.Fatalf("hold the queue's lock: %v", err)
	}
	if _, err := holder.Exec(ctx, `insert into search_items_queue (kind, item_id) values ('issue', 'Q-4'), ('issue', 'Q-5')`); err != nil {
		t.Fatal(err)
	}
	fake.AwaitArmedAt(t, "the sampler's sleep before second 1", second(1))
	fake.Set(second(1))
	testwait.Until(t, "second 1's count to wait on the holder's lock", func() (int, bool) {
		n := queueCountsRunning(t, database.Pool, name, "Lock")
		return n, n == 1
	})
	fake.AwaitArmedAt(t, "the sampler's sleep before second 2", second(2))
	fake.Set(second(2))
	fake.AwaitArmedAt(t, "the sampler's sleep before second 3, armed once second 2 is posted", second(3))
	if r := queueReading(sampler); !slices.EqualFunc(r.Missed, []time.Time{second(2)}, time.Time.Equal) || len(r.Seconds) != 1 {
		t.Fatalf("while second 1's count waits, the sampler posts %d counts and missed seconds %v (%q), want second 0's count and second 2 missed", len(r.Seconds), r.Missed, logged.String())
	}
	if n := queueCountsRunning(t, database.Pool, name, ""); n != 1 {
		t.Fatalf("the server runs %d counts of the queue while second 1's waits, want 1: no count queued behind it", n)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	awaitQueueSeconds(t, sampler, 2)
	fake.Set(second(3))

	got := testwait.Receive(t, "the sampler's loop to end after second 3, the window's last", ended)
	want := []queueCountSecond{{At: second(0), Count: 3}, {At: second(1), Count: 5}, {At: second(3), Count: 5}}
	if !sameQueueSeconds(got.Seconds, want) || !slices.EqualFunc(got.Missed, []time.Time{second(2)}, time.Time.Equal) || got.Failures != 0 || got.TableMissing {
		t.Fatalf("the sampler posted %+v (%q), want counts %+v, second 2 missed and nothing failed", got, logged.String(), want)
	}
}

// TestTheQueueCountPostsEachSecondsCountAndTheLargest: over a window of three seconds that crosses
// a minute, the queue holds 3 rows, then 7, then 2, and the sampler posts each count at its
// second. The judge posts the largest, 7, and the missed seconds, none, each ungated, and
// report.json's readings hold the count's 1-minute series, each minute's largest count, which
// REPORT.md names.
func TestTheQueueCountPostsEachSecondsCountAndTheLargest(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	setQueueRows(t, database.Pool, 3)
	start := time.Date(2026, 12, 3, 9, 0, 58, 0, time.UTC)
	second := func(n int) time.Time { return start.Add(time.Duration(n) * time.Second) }
	fake := clocktest.New(start)
	sampler := &queueSampler{clock: fake}
	ended, logged := runQueueSampler(t, sampler, database.Pool.Config().ConnString(), start, second(2))
	awaitQueueSeconds(t, sampler, 1)
	setQueueRows(t, database.Pool, 7)
	fake.AwaitArmedAt(t, "the sampler's sleep before second 1", second(1))
	fake.Set(second(1))
	awaitQueueSeconds(t, sampler, 2)
	setQueueRows(t, database.Pool, 2)
	fake.AwaitArmedAt(t, "the sampler's sleep before second 2", second(2))
	fake.Set(second(2))

	got := testwait.Receive(t, "the sampler's loop to end after second 2, the window's last", ended)
	want := []queueCountSecond{{At: second(0), Count: 3}, {At: second(1), Count: 7}, {At: second(2), Count: 2}}
	if !sameQueueSeconds(got.Seconds, want) || len(got.Missed) != 0 || got.Failures != 0 {
		t.Fatalf("the sampler posted %+v (%q), want counts %+v and nothing missed or failed", got, logged.String(), want)
	}

	in := judgeInput{Window: windowSeries{Delta: map[string]float64{}}, QueueCount: &got}
	ms := runJudgeMeasures(in)
	ungatedValue(t, ms, "db.search_items_queue.count.max", 7)
	ungatedValue(t, ms, "db.search_items_queue.count.missed_seconds", 0)
	rep := reportOf(in, reportRun{}, ms)
	var points []cloudsqlGaugePoint
	if rep.Readings != nil {
		for _, s := range rep.Readings.Series {
			if s.ID == "db.search_items_queue.count" {
				points = s.Points
			}
		}
	}
	minute := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	if wantPoints := []cloudsqlGaugePoint{{At: minute, Value: 7}, {At: minute.Add(time.Minute), Value: 2}}; !slices.EqualFunc(points, wantPoints, func(a, b cloudsqlGaugePoint) bool {
		return a.At.Equal(b.At) && a.Value == b.Value
	}) {
		t.Errorf("readings.series db.search_items_queue.count is %+v, want %+v, each minute's largest count", points, wantPoints)
	}
	if md := renderReportMarkdown(rep); !strings.Contains(md, "| db.search_items_queue.count.max | pass | 7 count |") || !strings.Contains(md, "1-minute series: db.search_items_queue.count") {
		t.Errorf("REPORT.md gives no largest count of 7 or no count series:\n%s", md)
	}
}

// TestTheQueueCountPostsADatabaseWithoutTheQueueAsSuch: on a database that holds no
// search_items_queue the sampler posts the table as missing and counts nothing, missing, losing and
// failing no second, and the judge holds the largest count and the missed seconds unmeasured and
// ungated, naming the missing table, so the run does not fail for it.
func TestTheQueueCountPostsADatabaseWithoutTheQueueAsSuch(t *testing.T) {
	t.Parallel()
	dsn := testdb.DatabaseOn(t, shapeTestAdmin(t), "", "queue_count_test")
	start := time.Date(2026, 12, 3, 9, 0, 0, 0, time.UTC)
	sampler := &queueSampler{clock: clocktest.New(start)}
	ended, logged := runQueueSampler(t, sampler, dsn, start, start.Add(3*time.Second))
	got := testwait.Receive(t, "the sampler to end on a database without the queue", ended)
	if !got.TableMissing || got.Lost != "" || len(got.Seconds) != 0 || len(got.Missed) != 0 || got.Failures != 0 {
		t.Fatalf("the sampler posted %+v (%q), want the table missing and no count, missed second, loss or failure", got, logged.String())
	}
	ms := runJudgeMeasures(judgeInput{Window: windowSeries{Delta: map[string]float64{}}, QueueCount: &got})
	for _, id := range []string{"db.search_items_queue.count.max", "db.search_items_queue.count.missed_seconds"} {
		ungatedUnmeasured(t, ms, id, "the database holds no search_items_queue")
	}
}

func runQueueSampler(t *testing.T, sampler *queueSampler, url string, from, to time.Time) (<-chan pgQueueCount, *logtest.Buffer) {
	t.Helper()
	logged := &logtest.Buffer{}
	ctx, stop := context.WithCancel(context.Background())
	ended, looped := make(chan pgQueueCount, 1), make(chan struct{})
	go func() {
		defer close(looped)
		ended <- sampler.loop(ctx, url, from, to, log.New(logged, "", 0))
	}()
	t.Cleanup(func() { stop(); <-looped })
	return ended, logged
}

func queueReading(q *queueSampler) pgQueueCount {
	q.mu.Lock()
	defer q.mu.Unlock()
	r := q.out
	r.Seconds, r.Missed = slices.Clone(r.Seconds), slices.Clone(r.Missed)
	return r
}

func awaitQueueSeconds(t *testing.T, q *queueSampler, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the sampler to post %d counts", n), func() (pgQueueCount, bool) {
		r := queueReading(q)
		return r, len(r.Seconds) == n
	})
}

func setQueueRows(t *testing.T, pool *store.Pool, n int) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `with gone as (delete from search_items_queue)
		insert into search_items_queue (kind, item_id) select 'issue', 'Q-' || g from generate_series(1, $1) g`, n); err != nil {
		t.Fatalf("set the queue to %d rows: %v", n, err)
	}
}

func queueCountsRunning(t *testing.T, pool *store.Pool, database, waitType string) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `select count(*) from pg_stat_activity
		where datname = $1 and query = 'select count(*) from search_items_queue' and state = 'active'
		  and ($2 = '' or wait_event_type = $2)`, database, waitType).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func sameQueueSeconds(got, want []queueCountSecond) bool {
	return slices.EqualFunc(got, want, func(a, b queueCountSecond) bool { return a.At.Equal(b.At) && a.Count == b.Count })
}

// TestPGStatsReadsTheBlocksOfEachRelationFromARealServer: a table, its long texts and its index each count
// apart, a partition names the table it is part of, and a rebuilt index has no count.
func TestPGStatsReadsTheBlocksOfEachRelationFromARealServer(t *testing.T) {
	ctx := t.Context()
	db, err := openPGStats(ctx, testdb.DatabaseOn(t, shapeTestAdmin(t), "", "pgblocks_test"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.close()
	conn := db.(*pgxStatsDB).conn
	exec := func(statements ...string) {
		t.Helper()
		for _, s := range statements {
			if _, err := conn.Exec(ctx, s); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
	}
	read := func() pgBlocksReading {
		t.Helper()
		exec("select pg_stat_force_next_flush()")
		r, err := db.relationBlocks(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	exec(`create table pg_stat_statements_info as select now() as stats_reset`,
		`create table search_items (id bigint primary key, body text)`,
		`alter table search_items alter column body set storage external`,
		`insert into search_items select g, repeat('x', 9000) from generate_series(1, 200) g`,
		`create table meaning_vectors (project text, id bigint, primary key (project, id)) partition by list (project)`,
		`create table meaning_vectors_default partition of meaning_vectors default`,
		`insert into meaning_vectors select 'p', g from generate_series(1, 500) g`)
	start := read()
	exec(`set enable_seqscan = off`, `select sum(length(body || 'y')) from search_items where id > 0`, `select count(*) from meaning_vectors_default where project = 'p'`)
	end := read()
	got := map[string]relationBlocks{}
	blocks := pgBlocksBetween(start, end, nil, nil, true)
	for _, r := range blocks.Relations {
		got[strings.Join([]string{r.Table, r.Of, r.Part, r.Index, r.Method}, "/")] = r
	}
	for _, want := range []string{"search_items//table//", "search_items//long texts//", "search_items//index/search_items_pkey/btree",
		"meaning_vectors_default/meaning_vectors/index/meaning_vectors_default_pkey/btree"} {
		if r, held := got[want]; !held || r.ReadBytes+r.Hits <= 0 || r.SizeBytes <= 0 || r.Unread != "" {
			t.Errorf("%s is %+v, want its blocks of the window and its size; the reading is %+v", want, r, blocks)
		}
	}
	exec(`reindex index concurrently search_items_pkey`)
	for _, r := range pgBlocksBetween(start, read(), nil, nil, true).Relations {
		if r.Index == "search_items_pkey" && r.Unread != "rebuilt in the window" {
			t.Errorf("the rebuilt index is %+v, want it not read", r)
		}
	}
}
