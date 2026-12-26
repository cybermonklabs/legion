package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/embedqueue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/kepttriggers"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/upkeep"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openSamplerTestDB(t *testing.T) (*pgx.Conn, string) {
	t.Helper()
	return openSamplerTestDBFrom(t, "template0")
}

func openSamplerTestDBFrom(t *testing.T, template string) (*pgx.Conn, string) {
	t.Helper()
	admin := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if admin == "" {
		testdb.SkipOutsideCI(t, "DISPATCH_TEST_DATABASE_URL is required for the replay Postgres reader")
	}
	dsn := testdb.DatabaseOn(t, admin, template, "replay_sampler")
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn, dsn
}

//nolint:paralleltest // the database read must be within one wall-clock second of the window end.
func TestTheWindowEndReadingIsTakenAtTheWindowsEnd(t *testing.T) {
	for _, tc := range []struct {
		name, sql, enqueue string
		want               int
	}{
		{"base", `create table public.embeddings (content_hash text, embedded_hash text, dead boolean);
			insert into public.embeddings values ('a', null, false), ('b', 'b', false), ('c', 'b', true)`,
			`insert into public.embeddings values ('new title', null, false)`, 1},
		{"head", `create table public.embedding_queue (
				kind text default 'issue', id text default gen_random_uuid()::text, dead boolean,
				primary key (kind, id)
			);
			create table public.search_upkeep_marks (key text, source text);
			insert into public.embedding_queue (dead) values (false), (false), (true)`,
			`insert into public.embedding_queue (dead) values (false)`, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, dsn := openSamplerTestDB(t)
			if _, err := conn.Exec(t.Context(), tc.sql); err != nil {
				t.Fatal(err)
			}
			query, err := replayPendingQuery(t.Context(), conn)
			if err != nil {
				t.Fatal(err)
			}
			end := time.Now().Add(100 * time.Millisecond)
			got, err := readReplayPendingAt(t.Context(), conn, query, end)
			if err != nil {
				t.Fatal(err)
			}
			if delay := got.At.Sub(end); delay < 0 || delay > time.Second {
				t.Errorf("database read at %s, %s after window end; want within 1 s after %s", got.At, delay, end)
			}
			if got.Count != tc.want {
				t.Errorf("pending rows = %d, want %d", got.Count, tc.want)
			}

			writes, err := pgxpool.New(t.Context(), dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(writes.Close)
			frozen, err := readReplayPending(t.Context(), conn, func(ctx context.Context, tx pgx.Tx) (int, error) {
				var isolation, readOnly string
				if err := tx.QueryRow(ctx, `select current_setting('transaction_isolation'), current_setting('transaction_read_only')`).Scan(&isolation, &readOnly); err != nil {
					return 0, err
				}
				if isolation != "repeatable read" || readOnly != "on" {
					return 0, fmt.Errorf("sampling transaction is %q, read only %q", isolation, readOnly)
				}
				if _, err := writes.Exec(ctx, tc.enqueue); err != nil {
					return 0, err
				}
				return query(ctx, tx)
			})
			if err != nil || frozen.Count != tc.want {
				t.Fatalf("read after a concurrent commit = %+v (%v), want %d from the timestamp's snapshot", frozen, err, tc.want)
			}

			const n = 300
			issues := seedBurstIssues(t, conn, n)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if _, err := writes.Exec(r.Context(), tc.enqueue); err != nil {
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
				w.WriteHeader(http.StatusNoContent)
			}))
			t.Cleanup(server.Close)
			a := newAPI(server.URL, "local-test-bearer", 8)
			t.Cleanup(a.client.CloseIdleConnections)
			start := time.Now()
			end = start.Add(2 * time.Second)
			done := make(chan windowEndBurstRecord, 1)
			go func() { done <- runWindowEndBurst(t.Context(), a, issues, start, end) }()
			got, err = readReplayPendingAt(t.Context(), conn, query, end)
			burst := <-done
			if burstErr := burst.failure(); burstErr != nil {
				t.Fatal(burstErr)
			}
			if delay := got.At.Sub(end); err != nil || delay < 0 || delay > time.Second || got.Count != tc.want+1+n {
				t.Errorf("burst reading = %+v (%v), want %d pending and a time within 1 s of window end", got, err, tc.want+1+n)
			}
		})
	}
}

func headSamplerTemplate(t *testing.T) string {
	t.Helper()
	ctx := t.Context()
	conn, dsn := openSamplerTestDBFrom(t, "template1")
	defer func() {
		if err := conn.Close(context.Background()); err != nil {
			t.Errorf("close the sampler template connection: %v", err)
		}
	}()
	db, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Pool.Close()
	if err := db.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, kepttriggers.DropSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, `update search_upkeep_state set activated_at = now(), ages_filled_at = now() where id`); err != nil {
		t.Fatal(err)
	}
	return conn.Config().Database
}

func TestTheHeadsPendingWorkCountsTheItemsTheWorkerWouldQueue(t *testing.T) {
	t.Parallel()
	template := headSamplerTemplate(t)
	for _, tc := range []struct {
		name        string
		queuedB     bool
		dead        bool
		edits       []string
		keepTitle   bool
		queueWindow bool
		want        int
	}{
		{name: "edit A to B", edits: []string{"B"}, want: 1},
		{name: "edits A to B to A", edits: []string{"B", "A"}, want: 0},
		{name: "queued B then back to A", queuedB: true, edits: []string{"A"}, want: 0},
		{name: "queued B and mark for C", queuedB: true, edits: []string{"C"}, want: 1},
		{name: "dead B without a mark", queuedB: true, dead: true, want: 0},
		{name: "dead B and unchanged B", queuedB: true, dead: true, keepTitle: true, want: 0},
		{name: "dead B edited to C", queuedB: true, dead: true, edits: []string{"C"}, want: 1},
		{name: "dead B edited to C and back to B", queuedB: true, dead: true, edits: []string{"C", "B"}, want: 1},
		{name: "queued window", queueWindow: true, want: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			dsn := testdb.DatabaseOn(t, os.Getenv("DISPATCH_TEST_DATABASE_URL"), template, "replay_head")
			db, err := store.Open(ctx, dsn)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(db.Pool.Close)
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := db.Pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			exec(`insert into projects (key, name, default_assignee) values ('PEND', 'Pending', 'alice')`)
			exec(`insert into issues (key, project_key, number, title, created_by, rank)
				values ('PEND-1', 'PEND', 1, 'A', '{"kind":"user","id":"alice"}', 'A')`)
			dev := embed.NewDev()
			vectors, err := dev.Embed(ctx, []string{"A"}, embed.InputDocument)
			if err != nil {
				t.Fatal(err)
			}
			exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedded_hash, model, embedding)
				select 'issue', 'PEND-1', 'A', hash, hash, $1, $2::vector
				from (select encode(sha256(convert_to('A', 'UTF8')), 'hex') as hash) h`,
				dev.Identity(), embed.Literal(vectors[0]))
			edit := func(title string) {
				exec(`update issues set title = $1 where key = 'PEND-1'`, title)
			}
			if tc.queuedB {
				edit("B")
				exec(`insert into embedding_queue (kind, id, text_snapshot, content_hash, project_key, dead, dead_model)
					values ('issue', 'PEND-1', 'B', encode(sha256(convert_to('B', 'UTF8')), 'hex'), 'PEND', $1,
					        case when $1 then $2 end)`, tc.dead, dev.Identity())
			}
			exec(`delete from search_upkeep_marks where source = any($1) and source = 'issue_text'`, upkeep.OwnSources)
			for _, title := range tc.edits {
				edit(title)
			}
			writeCount := len(tc.edits)
			if tc.keepTitle {
				exec(`update issues set created_at = created_at - interval '1 second' where key = 'PEND-1'`)
				writeCount++
			}
			if tc.queueWindow {
				exec(`select embedding_windows_enqueue('document_block', 'test-document', '[{"suffix":"window","text":"Window text","covers":["block"]}]')`)
			}

			pooled, err := db.Pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(pooled.Release)
			conn := pooled.Conn()
			query, err := replayPendingQuery(ctx, conn)
			if err != nil {
				t.Fatal(err)
			}
			check := func(stage string, want int) {
				t.Helper()
				got, err := readReplayPending(ctx, conn, query)
				if err != nil || got.Count != want {
					t.Fatalf("%s: pending count = %d (%v), want %d", stage, got.Count, err, want)
				}
			}
			var marks int
			if err := db.Pool.QueryRow(ctx, `select count(*) from search_upkeep_marks
				where source = any($1) and source = 'issue_text'`, upkeep.OwnSources).Scan(&marks); err != nil {
				t.Fatal(err)
			}
			if marks != writeCount {
				t.Fatalf("worker stopped with %d text marks, want %d", marks, writeCount)
			}
			check("worker stopped", tc.want)
			leases := storetest.RawLeases(t, db.Pool)
			workerCtx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() {
				defer close(done)
				upkeep.Run(workerCtx, upkeep.Config{Leases: leases})
			}()
			stop := sync.OnceFunc(func() {
				cancel()
				testwait.Receive(t, "the search upkeep worker to stop", done)
			})
			t.Cleanup(stop)
			testwait.Eventually(t, "the search upkeep worker to apply the marks", func() bool {
				var drained bool
				if err := db.Pool.QueryRow(ctx, `select not exists (
					select from search_upkeep_marks where source = any($1))`, upkeep.OwnSources).Scan(&drained); err != nil {
					t.Fatal(err)
				}
				return drained
			})
			stop()
			check("after applying marks", tc.want)

			holder := uuid.New()
			hold, err := duty.TryHold(ctx, leases, embedqueue.HoldName, holder, duty.HoldOptions{
				TTL: 15 * time.Second, Renew: 5 * time.Second, Margin: 2 * time.Second,
			})
			if err != nil || hold == nil {
				t.Fatalf("take embedding queue hold: %v", err)
			}
			t.Cleanup(func() {
				release, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				if err := hold.Release(release); err != nil {
					t.Errorf("release embedding queue hold: %v", err)
				}
			})
			stored, failed, blocked, throttled, err := embedqueue.ProcessBatch(ctx, embedqueue.Deps{
				Store: db, Embedder: dev, Leases: leases, Holder: holder,
			})
			if err != nil || stored != tc.want || failed != 0 || blocked || throttled {
				t.Fatalf("store: stored %d, failed %d, blocked %v, throttled %v (%v); want %d stored with no failures",
					stored, failed, blocked, throttled, err, tc.want)
			}
			check("after storing the embeddings", 0)
		})
	}
}

func TestTheLoadSignalCountsTransactionsNotConnections(t *testing.T) {
	t.Parallel()
	reader, dsn := openSamplerTestDB(t)
	other, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := other.Close(context.Background()); err != nil {
			t.Errorf("close the other load-signal connection: %v", err)
		}
	}()
	check := func(want int) {
		t.Helper()
		n, at, err := textversions.ReadLoadSignal(t.Context(), reader)
		if err != nil || n != want || at.IsZero() {
			t.Errorf("read %d backends at %s (%v), want %d with a database time", n, at, err, want)
		}
	}
	check(0)
	tx, err := other.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := tx.Rollback(context.Background()); err != nil && !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("roll back the load-signal transaction: %v", err)
		}
	}()
	check(1)
}

func TestTheBacklogTimesFromTheWindowsEnd(t *testing.T) {
	t.Parallel()
	end := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		pending  int
		samples  []replayCountSample
		want     float64
		minimum  int
		adequate bool
	}{
		{"cleared during grace", 3, []replayCountSample{
			{At: end.Add(500 * time.Millisecond), Count: 2}, {At: end.Add(1500 * time.Millisecond)},
		}, 1.5, 1, true},
		{"sampler cannot supply positive window-end count", 0, []replayCountSample{
			{At: end.Add(-500 * time.Millisecond), Count: 1}, {At: end.Add(500 * time.Millisecond)},
		}, -1, 1, false},
		{"ignore empty reads before the backlog was observed", 1, []replayCountSample{
			{At: end.Add(100 * time.Millisecond)}, {At: end.Add(1100 * time.Millisecond)},
		}, 1.1, 1, true},
		{"no empty read yet", 1, []replayCountSample{
			{At: end.Add(500 * time.Millisecond), Count: 1},
		}, -1, 0, false},
		{"base with 287 falls short", 287, []replayCountSample{{At: end.Add(time.Second)}}, 1, minBaseReplayPending, false},
		{"base with 288 meets the minimum", 288, []replayCountSample{{At: end.Add(time.Second)}}, 1, minBaseReplayPending, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := t.TempDir()
			win := metaFile{WindowEnd: end, PendingAtWindowEnd: &tc.pending, PendingReadAt: end.Add(200 * time.Millisecond),
				WindowEndBurst: &windowEndBurstRecord{Issues: 480, OK: 480, StartedAt: end.Add(-30 * time.Second), LastAnswerAt: end.Add(-time.Second)}, StubLatency: "2s"}
			if err := writePGJSON(filepath.Join(step, "meta.json"), win); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(step, "drain.json")
			if err := writePGJSON(path, replayDrain{
				Start: end.Add(20 * time.Second), End: end.Add(22 * time.Second), Seconds: 2, Reason: "drained",
			}); err != nil {
				t.Fatal(err)
			}
			if err := recordReplayEmbeddingDrain(step, tc.samples); err != nil {
				t.Fatal(err)
			}
			var got replayDrain
			if err := readJSONFile(path, &got); err != nil {
				t.Fatal(err)
			}
			if got.PendingAtWindowEnd == nil || *got.PendingAtWindowEnd != tc.pending || !got.PendingReadAt.Equal(win.PendingReadAt) ||
				got.WindowEndBurst == nil || *got.WindowEndBurst != *win.WindowEndBurst || got.StubLatency != win.StubLatency {
				t.Errorf("drain record = %+v; want backlog %d at %s, burst %+v at %s stub latency", got, tc.pending, win.PendingReadAt, win.WindowEndBurst, win.StubLatency)
			}
			if got.Reason != "drained" || got.Seconds != 2 {
				t.Errorf("coverage drain = %q after %gs, want drained after 2s", got.Reason, got.Seconds)
			}
			if tc.want < 0 {
				if got.EmbeddingDrainSecs != nil || got.EmbeddingDrainedAt != nil {
					t.Errorf("recorded an embedding drain time without evidence of a backlog that cleared: %+v", got)
				}
			} else if got.EmbeddingDrainSecs == nil || *got.EmbeddingDrainSecs != tc.want ||
				got.EmbeddingDrainedAt == nil || !got.EmbeddingDrainedAt.Equal(end.Add(time.Duration(tc.want*float64(time.Second)))) {
				t.Errorf("embedding drain = %+v, want the first empty reading at %.3fs after window_end", got, tc.want)
			}
			if tc.minimum != 0 {
				if ok, err := got.backlogAtLeast(tc.minimum); err != nil || ok != tc.adequate {
					t.Errorf("backlog of %d at minimum %d accepted = %t (%v), want %t", tc.pending, tc.minimum, ok, err, tc.adequate)
				}
			} else if _, err := got.backlogAtLeast(1); err == nil {
				t.Error("a positive backlog without a later empty reading must not pass")
			}
		})
	}
}

func TestTheBoundIsTheSmallestCountThatOnePercentOrFewerReach(t *testing.T) {
	t.Parallel()
	file, err := os.Open(filepath.Join("testdata", "load-signal-histogram.sample"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			t.Errorf("close the load-signal histogram: %v", err)
		}
	}()
	histogram := map[int]int{}
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		var value, count int
		if _, err := fmt.Sscan(line, &value, &count); err != nil || value < 0 || count <= 0 {
			t.Fatalf("bad histogram entry %q: %v", line, err)
		}
		histogram[value] = count
	}
	if err := scanner.Err(); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		hist map[int]int
		want int
	}{
		{"calibration, p99 was 1", histogram, 2},
		{"exactly 1% at or above the bound", map[int]int{0: 98, 2: 1, 5: 1}, 3},
		{"all zero", map[int]int{0: 100}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := loadSignalBound(tc.hist); got != tc.want {
				t.Errorf("loadSignalBound(%v) = %d, want %d", tc.hist, got, tc.want)
			}
		})
	}
}
