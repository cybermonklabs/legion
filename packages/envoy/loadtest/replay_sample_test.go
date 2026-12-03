package main

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func openSamplerTestDB(t *testing.T) (*pgx.Conn, string) {
	t.Helper()
	admin := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if admin == "" {
		testdb.SkipOutsideCI(t, "DISPATCH_TEST_DATABASE_URL is required for the replay Postgres reader")
	}
	dsn := testdb.DatabaseOn(t, admin, "template0", "replay_sampler")
	conn, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn, dsn
}

func TestTheWindowEndReadingIsTakenAtTheWindowsEnd(t *testing.T) {
	for _, tc := range []struct {
		name, sql, enqueue string
		want               int
	}{
		{"base", `create table public.embeddings (content_hash text, embedded_hash text, dead boolean);
			insert into public.embeddings values ('a', null, false), ('b', 'b', false), ('c', 'b', true)`,
			`insert into public.embeddings values ('new title', null, false)`, 1},
		{"head", `create table public.embedding_queue (dead boolean);
			insert into public.embedding_queue values (false), (false), (true)`,
			`insert into public.embedding_queue values (false)`, 2},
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
			// Commit another row after the timestamp's statement has taken the snapshot.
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

func TestTheLoadSignalCountsTransactionsNotConnections(t *testing.T) {
	reader, dsn := openSamplerTestDB(t)
	other, err := pgx.Connect(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(context.Background())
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
	defer tx.Rollback(context.Background())
	check(1)
}

func TestTheBacklogTimesFromTheWindowsEnd(t *testing.T) {
	end := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name     string
		pending  int
		samples  []replayCountSample
		want     float64 // negative when the comparison has no time to report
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
	file, err := os.Open(filepath.Join("testdata", "load-signal-histogram.sample"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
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
