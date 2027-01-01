//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type trialNotes []string

func (n *trialNotes) add(format string, args ...any) {
	note := fmt.Sprintf(format, args...)
	*n = append(*n, note)
	fmt.Fprintf(os.Stderr, "NOTE %s %s\n", time.Now().UTC().Format("15:04:05"), note)
}

func spread(waits []time.Duration) string {
	if len(waits) == 0 {
		return "none"
	}
	sorted := slices.Sorted(slices.Values(waits))
	at := func(share float64) time.Duration {
		return sorted[int(share*float64(len(sorted)-1))].Round(10 * time.Microsecond)
	}
	return fmt.Sprintf("n %d, shortest %s, middle %s, 95 of 100 within %s, longest %s", len(sorted), at(0), at(0.5), at(0.95), at(1))
}

func awaitUntold(ctx context.Context, standby store.Queryer, position string) error {
	poll := time.NewTicker(time.Millisecond)
	defer poll.Stop()
	for {
		var replayed bool
		if err := standby.QueryRow(ctx, replayedPositionQuery, position).Scan(&replayed); err != nil {
			return err
		}
		if replayed {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-poll.C:
		}
	}
}

func trialWrite(t *testing.T, primary *store.Store, commit, half bool, rows int) (position string, end func()) {
	t.Helper()
	ctx := t.Context()
	for {
		tellPrimary(t, primary)
		tx, err := primary.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		var from string
		if err := tx.QueryRow(ctx, `select pg_current_wal_insert_lsn()::text from set_config('synchronous_commit', 'off', true)`).Scan(&from); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `insert into standby_rest select repeat(md5(random()::text), 1 + (random() * 9)::int) from generate_series(1, $1::int)`, rows); err != nil {
			t.Fatal(err)
		}
		end = func() { _ = tx.Rollback(ctx) }
		if commit {
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			end = func() {}
		}
		if !half {
			position, err := flushedPosition(ctx, primary.Pool)
			if err != nil {
				t.Fatal(err)
			}
			return position, end
		}
		for began := time.Now(); time.Since(began) < time.Second; time.Sleep(time.Millisecond) {
			var half bool
			if err := primary.Pool.QueryRow(ctx, `select flushed::text,
				flushed > $1::text::pg_lsn and pg_current_wal_insert_lsn() > flushed and mod(flushed - '0/0'::pg_lsn, current_setting('wal_block_size')::numeric) = 0
				from pg_current_wal_flush_lsn() flushed`, from).Scan(&position, &half); err != nil {
				t.Fatal(err)
			}
			if half {
				return position, end
			}
		}
		end()
	}
}

func trialOfTheRule(t *testing.T, notes *trialNotes) {
	w := newStandbyWorld(t)
	apitest.SeedExec(t, w.primary, "the table of the write that stops", standbyRestTable)
	told := &storetest.StatementRecorder{}
	asked := storetest.Reopened(t, w.primary, func(config *pgxpool.Config) { config.ConnConfig.Tracer = told })
	w.standby = startStandby(t, w.primary).open(t, w.sent)
	var fsync, writer string
	if err := w.primary.Pool.QueryRow(t.Context(), `select current_setting('fsync'), current_setting('wal_writer_delay')`).Scan(&fsync, &writer); err != nil {
		t.Fatal(err)
	}
	notes.add("the primary: fsync %s, wal_writer_delay %s", fsync, writer)
	for _, c := range []struct {
		name         string
		commit, half bool
		rows         int
	}{
		{"rows written, the transaction left open", false, true, 200},
		{"rows committed with synchronous_commit off", true, true, 200},
		{"one row committed with synchronous_commit off", true, false, 1},
	} {
		for _, message := range []bool{true, false} {
			var waits []time.Duration
			late, from := 0, len(told.Statements())
			for range 200 {
				position, end := trialWrite(t, w.primary, c.commit, c.half, c.rows)
				began := time.Now()
				if message {
					if err := awaitReplay(testwait.Context(t), asked.Pool, w.standby.Pool, position); err != nil {
						t.Fatal(err)
					}
				} else {
					ctx, cancel := context.WithTimeout(t.Context(), time.Second)
					err := awaitUntold(ctx, w.standby.Pool, position)
					cancel()
					if errors.Is(err, context.DeadlineExceeded) || err != nil && ctx.Err() != nil {
						late++
					} else if err != nil {
						t.Fatal(err)
					}
				}
				waits = append(waits, time.Since(began))
				end()
			}
			notes.add("%s | message %t | %s | not there after 1 s: %d | messages sent %d", c.name, message, spread(waits), late, len(told.Statements())-from)
		}
	}
	var long []time.Duration
	for range 6 {
		position, end := trialWrite(t, w.primary, false, true, 200)
		began := time.Now()
		if err := awaitUntold(testwait.Context(t), w.standby.Pool, position); err != nil {
			t.Fatal(err)
		}
		long = append(long, time.Since(began).Round(time.Millisecond))
		end()
	}
	notes.add("rows written, the transaction left open, no message, no limit: %v", long)

	var calls []time.Duration
	bytes := map[int64]int{}
	snapshot := func() (seen string) {
		if err := w.standby.Pool.QueryRow(t.Context(), `select pg_current_snapshot()::text`).Scan(&seen); err != nil {
			t.Fatal(err)
		}
		return seen
	}
	tellPrimary(t, w.primary)
	before := snapshot()
	for range 200 {
		var from, to string
		var cost int64
		if err := w.primary.Pool.QueryRow(t.Context(), `select pg_current_wal_insert_lsn()::text`).Scan(&from); err != nil {
			t.Fatal(err)
		}
		began := time.Now()
		tellPrimary(t, w.primary)
		calls = append(calls, time.Since(began))
		if err := w.primary.Pool.QueryRow(t.Context(), `select pg_current_wal_insert_lsn()::text, (pg_current_wal_insert_lsn() - $1::text::pg_lsn)::bigint`, from).Scan(&to, &cost); err != nil {
			t.Fatal(err)
		}
		bytes[cost]++
	}
	if err := awaitReplay(testwait.Context(t), w.primary.Pool, w.standby.Pool, w.position(t)); err != nil {
		t.Fatal(err)
	}
	notes.add("200 messages on an idle primary: the call took %s; bytes of log to calls %v; the standby's snapshot %s before and %s after", spread(calls), bytes, before, snapshot())
}

func trialOfColdReads(t *testing.T, notes *trialNotes) {
	s := newStandbyStates(t)
	s.save(t, 30)
	s.compare(t, true)
	var names []string
	for _, index := range readStandbyIndexes(t, s.database, "bm25") {
		names = append(names, index.Name)
	}
	var sizes string
	if err := s.database.Pool.QueryRow(t.Context(), `select string_agg(relname || ' ' || pg_relation_size(oid) / 8192, ', ' order by relname) from pg_class where relname = any($1) or relname = 'search_items'`, names).Scan(&sizes); err != nil {
		t.Fatal(err)
	}
	notes.add("blocks of 8 kB: %s", sizes)
	for _, lists := range []bool{false, true} {
		s.server.stop(t)
		s.server.start(t)
		watch := s.server.open(t, nil)
		opened, pool := storetest.ReopenedWithPool(t, s.database, func(config *pgxpool.Config) {
			s.server.at(config.ConnConfig)
			config.ConnConfig.Tracer = nil
		})
		read := func() (counts map[string][2]int64) {
			pool.Reset()
			testwait.Span(t, 300*time.Millisecond, "a server process writes its counts out when it ends, and nothing tells when it has")
			rows, err := watch.Pool.Query(t.Context(), `select indexrelname, idx_blks_read, idx_blks_hit from pg_statio_all_indexes where indexrelname = any($1)
				union all select 'rows of ' || relname, heap_blks_read, heap_blks_hit from pg_statio_all_tables where relname = 'search_items'
				union all select 'the whole database', blks_read, blks_hit from pg_stat_database where datname = current_database()`, names)
			if err != nil {
				t.Fatal(err)
			}
			counts = map[string][2]int64{}
			var name string
			var blocks, hits int64
			if _, err := pgx.ForEachRow(rows, []any{&name, &blocks, &hits}, func() error { counts[name] = [2]int64{blocks, hits}; return nil }); err != nil {
				t.Fatal(err)
			}
			return counts
		}
		from := read()
		for _, try := range []string{"cold", "again"} {
			s.served.Deps.SearchOneKeywordList, s.served.Deps.SearchOneListRestricted, s.served.Deps.Store = lists, lists, opened
			began := time.Now()
			answer := standbySearchAnswer(t, s.handler, "/api/v1/search?keywords_only=true&limit=50&q=aurora+tidewater", "alice")
			took := time.Since(began)
			api.ServerDetachedForTest(s.served).Wait()
			s.served.Deps.SearchOneKeywordList, s.served.Deps.SearchOneListRestricted, s.served.Deps.Store = false, false, s.database
			to := read()
			var lines []string
			for _, name := range slices.Sorted(maps.Keys(to)) {
				if to[name] != from[name] {
					lines = append(lines, fmt.Sprintf("%s read %d hit %d", name, to[name][0]-from[name][0], to[name][1]-from[name][1]))
				}
			}
			notes.add("a keyword search on the standby, one list %t, %s (%s, %d bytes of answer): %s", lists, try, took.Round(100*time.Microsecond), len(answer[0]), strings.Join(lines, "; "))
			from = to
		}
	}
	s.openStandby(t)
}

func trialOfRefusals(t *testing.T, notes *trialNotes) {
	w := newStandbyStates(t)
	w.server.settings = append(w.server.settings, "log_line_prefix=%p|")
	w.server.stop(t)
	w.server.start(t)
	w.openStandby(t)
	for range 20 {
		w.compare(t, false)
	}
	open, counts := map[string]string{}, map[string]int{}
	for line := range strings.SplitSeq(strings.ReplaceAll(w.server.server.Output.String(), "\n\t", " "), "\n") {
		process, text, found := strings.Cut(line, "|")
		if !found {
			continue
		}
		if at := strings.Index(text, "ERROR:  "); at >= 0 {
			open[process] = text[at:]
		}
		if _, statement, found := strings.Cut(text, "STATEMENT:  "); found && open[process] != "" {
			counts[fmt.Sprintf("%.120s <- %.90s", open[process], strings.Join(strings.Fields(statement), " "))]++
			delete(open, process)
		}
	}
	for _, line := range slices.Sorted(maps.Keys(counts)) {
		notes.add("%d times, paired by process: %s", counts[line], line)
	}
	notes.add("errors with no statement line of their process: %d", len(open))
}

func TestTrialOfTheWaitForAStandby(t *testing.T) {
	// Not parallel: a commit of another test writes the rest of the log that this test leaves unwritten.
	notes := &trialNotes{}
	defer func() { t.Errorf("THE NOTES\n%s", strings.Join(*notes, "\n")) }()
	for _, part := range []struct {
		name string
		run  func(*testing.T, *trialNotes)
	}{{"rule", trialOfTheRule}, {"cold", trialOfColdReads}, {"refusals", trialOfRefusals}} {
		if !t.Run(part.name, func(t *testing.T) { part.run(t, notes) }) {
			notes.add("THE PART %q FAILED", part.name)
		}
	}
}
