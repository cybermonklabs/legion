package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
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
	conn, _ := openSamplerTestDB(t)
	for _, tc := range []struct {
		name string
		sql  string
		want int
	}{
		{"base", `create table public.embeddings (content_hash text, embedded_hash text, dead boolean);
			insert into public.embeddings values ('a', null, false), ('b', 'b', false), ('c', 'b', true)`, 1},
		{"head", `create table public.embedding_queue (dead boolean);
			insert into public.embedding_queue values (false), (false), (true)`, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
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
		name    string
		pending int
		samples []replayCountSample
		want    float64 // negative when the comparison has no time to report
	}{
		{"cleared during grace", 3, []replayCountSample{
			{At: end.Add(500 * time.Millisecond), Count: 2}, {At: end.Add(1500 * time.Millisecond)},
		}, 1.5},
		{"sampler cannot supply positive window-end count", 0, []replayCountSample{
			{At: end.Add(-500 * time.Millisecond), Count: 1}, {At: end.Add(500 * time.Millisecond)},
		}, -1},
		{"ignore empty reads before the backlog was observed", 1, []replayCountSample{
			{At: end.Add(100 * time.Millisecond)}, {At: end.Add(1100 * time.Millisecond)},
		}, 1.1},
		{"no empty read yet", 1, []replayCountSample{
			{At: end.Add(500 * time.Millisecond), Count: 1},
		}, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			step := t.TempDir()
			win := replayWindowBacklog{WindowEnd: end, PendingAtWindowEnd: &tc.pending, PendingReadAt: end.Add(200 * time.Millisecond)}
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
			if got.PendingAtWindowEnd == nil || *got.PendingAtWindowEnd != tc.pending || !got.PendingReadAt.Equal(win.PendingReadAt) {
				t.Errorf("pending_at_window_end and pending_read_at = %+v; want the independent meta.json reading of %d at %s", got, tc.pending, win.PendingReadAt)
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
		})
	}
}
