package indexupkeep

import (
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// TestAShortCleanupReportsUnknownIndexScans: a cycle cleanup that ends before its first sample, 5 s
// after its start, logs index_scans=unknown. With samples every 20 ms, a cleanup held in its heap
// truncation, whose lock PostgreSQL waits for up to 5 s, by a session of the test's own that holds
// the table's ACCESS SHARE lock to the cleanup's end, is sampled in truncating heap, and its line
// logs the index scans that a reader of the test's own saw pg_stat_progress_vacuum show there. A
// cleanup the reader did not see in that phase is made owed and run again, five times at most.
func TestAShortCleanupReportsUnknownIndexScans(t *testing.T) {
	t.Parallel()
	t.Run("ended before the first sample", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, Config{})
		h.upkeep = h.buildWith(Config{Tables: named(t, "public.short")})
		h.graphTable("short", false, "a")
		h.owe("short")
		h.passAndSettle()
		cleaned := h.cleaned("short")
		if len(cleaned) != 1 || h.field(cleaned[0], "index_scans") != "unknown" || h.field(cleaned[0], "call") != "false" ||
			h.field(cleaned[0], "verbose") != "false" {
			t.Fatalf("the short cleanup logged %q, want one completion with index_scans unknown, call false and verbose false", cleaned)
		}
	})
	t.Run("sampled in truncating heap", func(t *testing.T) {
		t.Parallel()
		h := newHarness(t, Config{})
		h.upkeep = h.buildWith(Config{Tables: named(t, "public.trunc")})
		h.upkeep.progressEvery = 20 * time.Millisecond
		h.exec(`create table trunc (id serial primary key, kind text not null, embedding vector(3), pad text)
			with (autovacuum_enabled = false, vacuum_index_cleanup = off)`)
		h.exec(`insert into trunc (kind, embedding, pad) select 'a', array[random(), random(), random()]::vector, repeat(md5(g::text), 8)
			from generate_series(1, 2000) g`)
		h.hnsw("trunc", "a")
		// PostgreSQL waits for the truncation's lock at most 5 s, and in a full run of this
		// package under -race a cleanup held so ended within a second, before a reader saw the
		// phase: each attempt that misses it makes the cleanup owed again.
		for attempt := 1; ; attempt++ {
			h.exec(`insert into trunc (kind, embedding, pad) select 'a', array[random(), random(), random()]::vector, repeat(md5(g::text), 8)
				from generate_series(1, 2000) g`)
			h.exec(`delete from trunc where id > (select min(id) + 1999 from trunc)`)
			reader, err := h.connect().Begin(h.ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := reader.Exec(h.ctx, `select count(*) from trunc`); err != nil {
				t.Fatal(err)
			}
			h.owe("trunc")
			h.pass()
			pid, ok := h.recordedStart("trunc", true)
			if !ok {
				t.Fatalf("the pass recorded no cleanup start; the log:\n%s", h.logs.String())
			}
			// A reader at a fixed cadence of its own, since a wait whose polls space out could pass
			// over the phase.
			var seen *int64
			for len(h.upkeep.slot) > 0 {
				var phase *string
				var scans int64
				if err := h.db.Pool.QueryRow(h.ctx, `select (select phase from pg_stat_progress_vacuum where pid = $1),
					coalesce((select index_vacuum_count from pg_stat_progress_vacuum where pid = $1), 0)`, pid).Scan(&phase, &scans); err != nil {
					t.Fatal(err)
				}
				if phase != nil && *phase == "truncating heap" {
					seen = &scans
				}
				testwait.Pause(5 * time.Millisecond)
			}
			if err := reader.Rollback(h.ctx); err != nil {
				t.Fatal(err)
			}
			if seen == nil {
				if attempt == 5 {
					t.Fatal("control: in five cleanups the test's reader never saw one in truncating heap, so the sample it checks is not shown to be there")
				}
				continue
			}
			cleaned := h.cleaned("trunc")
			if len(cleaned) != attempt || h.field(cleaned[attempt-1], "index_scans") != strconv.FormatInt(*seen, 10) {
				t.Fatalf("the sampled cleanups logged %q, want %d completion(s), the last with index_scans %d", cleaned, attempt, *seen)
			}
			if phase := h.field(cleaned[attempt-1], "phase"); !afterIndexPhase(phase) {
				t.Errorf("the line's last sample is in %q, want a phase after the index rounds", phase)
			}
			h.field(cleaned[attempt-1], "sampled_at")
			return
		}
	})
}
