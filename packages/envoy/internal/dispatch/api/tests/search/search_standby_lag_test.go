//go:build testhooks

package search_test

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os/exec"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	lagRows     = 480_000
	lagWriters  = 6
	lagBatches  = 8
	lagSeedTime = 12 * time.Minute
	lagLimit    = time.Second
)

type lagSample struct {
	at                             time.Time
	flushed, received, replayed    int64
	sinceLastReplayedCommitSeconds float64
}

type lagSearch struct {
	asked  time.Time
	wait   time.Duration
	told   bool
	status string
}

type lagTrial struct {
	t                *testing.T
	notes            *trialNotes
	primary, standby *store.Store
	watch            *store.Store
	mu               sync.Mutex
	samples          []lagSample
	searches         []lagSearch
	saves            []time.Duration
	savedAt          []time.Time
}

func (l *lagTrial) text(database *store.Store, sql string, args ...any) string {
	l.t.Helper()
	var read *string
	if err := database.Pool.QueryRow(l.t.Context(), sql, args...).Scan(&read); err != nil {
		return "ERROR " + err.Error()
	}
	if read == nil {
		return "null"
	}
	return *read
}

func (l *lagTrial) long(sql string, args ...any) error {
	return storetest.WithoutStatementTimeout(l.t.Context(), l.primary.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(l.t.Context(), sql, args...)
		return err
	})
}

func (l *lagTrial) comments(rows int) {
	l.t.Helper()
	if err := l.long(`insert into comments (issue_key, author, body, created_at)
		select case when g % 2 = 0 then 'HOME-1' else 'SIDE-1' end, '{"kind":"user","id":"alice"}',
		       (select string_agg('w' || floor(power(random(), 3) * 60000 + 0 * w)::int, ' ') from generate_series(1, 60 + g % 120) w) || case when g % 5 = 0 then ' aurora tidewater' else '' end, now()
		  from generate_series(1, $1::int) g`, rows); err != nil {
		l.t.Fatalf("insert comments: %v", err)
	}
	apitest.DrainSearchItems(l.t, l.t.Context(), l.primary)
}

func (l *lagTrial) seed(rows int) {
	l.t.Helper()
	columns := l.text(l.primary, `select string_agg(quote_ident(attname), ', ' order by attnum) from pg_attribute
		where attrelid = 'search_items'::regclass and attnum > 0 and not attisdropped and attgenerated = ''`)
	values := l.text(l.primary, `select string_agg(case attname when 'id' then 'gen_random_uuid()::text' when 'text' then 'b.body' when 'search' then 'to_tsvector(''english'', b.body)' else 'm.' || quote_ident(attname) end, ', ' order by attnum) from pg_attribute
		where attrelid = 'search_items'::regclass and attnum > 0 and not attisdropped and attgenerated = ''`)
	var writers sync.WaitGroup
	failed := make(chan error, lagWriters)
	for range lagWriters {
		writers.Go(func() {
			failed <- l.long(`insert into search_items (`+columns+`) select `+values+`
				from (select * from search_items where kind = 'comment' order by id limit 1) m,
				     lateral (select (select string_agg('w' || floor(power(random(), 3) * 60000 + 0 * w)::int, ' ') from generate_series(1, 60 + g % 120) w) as body from generate_series(1, $1::int) g) b`, rows/lagWriters)
		})
	}
	writers.Wait()
	close(failed)
	for err := range failed {
		if err != nil {
			l.t.Fatalf("insert rows: %v", err)
		}
	}
}

func (l *lagTrial) writeOut() {
	l.t.Helper()
	unwritten, err := l.primary.SearchItemsUnwritten(l.t.Context())
	if err == nil {
		err = l.primary.WriteOutSearchIndexes(l.t.Context(), unwritten)
	}
	if err != nil {
		l.notes.add("a write-out failed: %v", err)
	}
}

func (l *lagTrial) sizes() string {
	return l.text(l.primary, `select string_agg(relname || ' ' || pg_size_pretty(pg_relation_size(oid)), ', ' order by pg_relation_size(oid) desc) from pg_class
		where relname in ('comments', 'search_items') or oid in (select indexrelid from pg_index where indrelid = 'search_items'::regclass and indexrelid in (select c.oid from pg_class c join pg_am a on a.oid = c.relam where a.amname = 'bm25'))`)
}

func (l *lagTrial) levels() string {
	return l.text(l.primary, `select string_agg(c.relname || ' ' || bm25_level_counts(c.oid::regclass)::text, ', ' order by c.relname) from pg_index i join pg_class c on c.oid = i.indexrelid join pg_am a on a.oid = c.relam
		where i.indrelid = 'search_items'::regclass and a.amname = 'bm25'`)
}

func (l *lagTrial) sampling(ctx context.Context) {
	every := time.NewTicker(20 * time.Millisecond)
	defer every.Stop()
	for ctx.Err() == nil {
		var s lagSample
		var since *float64
		err := l.watch.Pool.QueryRow(ctx, `select (pg_last_wal_receive_lsn() - '0/0'::pg_lsn)::bigint, (pg_last_wal_replay_lsn() - '0/0'::pg_lsn)::bigint,
			extract(epoch from clock_timestamp() - pg_last_xact_replay_timestamp())::float8`).Scan(&s.received, &s.replayed, &since)
		if err == nil {
			err = l.primary.Pool.QueryRow(ctx, `select (pg_current_wal_flush_lsn() - '0/0'::pg_lsn)::bigint`).Scan(&s.flushed)
		}
		if err == nil {
			s.at = time.Now()
			if since != nil {
				s.sinceLastReplayedCommitSeconds = *since
			}
			l.mu.Lock()
			l.samples = append(l.samples, s)
			l.mu.Unlock()
		}
		select {
		case <-ctx.Done():
		case <-every.C:
		}
	}
}

func (l *lagTrial) saving(ctx context.Context) {
	every := time.NewTicker(100 * time.Millisecond)
	defer every.Stop()
	for ctx.Err() == nil {
		began := time.Now()
		_, err := l.primary.Pool.Exec(ctx, `insert into comments (issue_key, author, body, created_at) values ('HOME-1', '{"kind":"user","id":"alice"}', 'Aurora beside the tidewater, saved while a join runs', now())`)
		if err == nil {
			_, err = l.primary.DrainSearchItemsQueue(ctx, versions.HeadForm)
		}
		if err != nil && ctx.Err() == nil {
			l.mu.Lock()
			l.notes.add("a save failed: %v", err)
			l.mu.Unlock()
		}
		l.mu.Lock()
		l.saves, l.savedAt = append(l.saves, time.Since(began)), append(l.savedAt, began)
		l.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-every.C:
		}
	}
}

func (l *lagTrial) searching(ctx context.Context, search func() string) {
	every := time.NewTicker(100 * time.Millisecond)
	defer every.Stop()
	var running sync.WaitGroup
	defer running.Wait()
	for ctx.Err() == nil {
		running.Go(func() {
			s := lagSearch{asked: time.Now()}
			position, err := flushedPosition(ctx, l.primary.Pool)
			if err != nil {
				return
			}
			bounded, cancel := context.WithTimeout(ctx, lagLimit)
			defer cancel()
			poll := time.NewTicker(time.Millisecond)
			defer poll.Stop()
			for {
				var replayed bool
				if err := l.watch.Pool.QueryRow(bounded, replayedPositionQuery, position).Scan(&replayed); err != nil || replayed {
					s.wait = time.Since(s.asked)
					if !replayed {
						s.status = "to the primary"
						if ctx.Err() != nil {
							return
						}
					}
					break
				}
				if !s.told && time.Since(s.asked) >= restOfTheLogAfter {
					s.told = true
					if err := writeRestOfTheLog(ctx, l.primary.Pool); err != nil {
						return
					}
				}
				select {
				case <-bounded.Done():
				case <-poll.C:
				}
			}
			if s.status == "" {
				s.status = search()
			}
			if ctx.Err() != nil {
				return
			}
			l.mu.Lock()
			l.searches = append(l.searches, s)
			l.mu.Unlock()
		})
		select {
		case <-ctx.Done():
		case <-every.C:
		}
	}
}

func megabytes(bytes int64) string { return fmt.Sprintf("%.1f MB", float64(bytes)/1e6) }

func (l *lagTrial) report(name string, from, to time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	var bytes []int64
	var behind []time.Duration
	var first, last lagSample
	at := 0
	for _, s := range l.samples {
		if s.at.Before(from) || s.at.After(to) {
			continue
		}
		if first.at.IsZero() {
			first = s
		}
		last = s
		bytes = append(bytes, max(0, s.flushed-s.replayed))
		for at < len(l.samples) && l.samples[at].flushed <= s.replayed {
			at++
		}
		lag := time.Duration(0)
		if at < len(l.samples) && l.samples[at].at.Before(s.at) {
			lag = s.at.Sub(l.samples[at].at)
		}
		behind = append(behind, lag)
	}
	if len(bytes) == 0 {
		l.notes.add("%s: no sample in %s", name, to.Sub(from))
		return
	}
	slices.Sort(bytes)
	part := func(share float64) string { return megabytes(bytes[int(share*float64(len(bytes)-1))]) }
	took := last.at.Sub(first.at).Seconds()
	var waits []time.Duration
	told, slow, away, statuses := 0, 0, 0, map[string]int{}
	for _, s := range l.searches {
		if s.asked.Before(from) || s.asked.After(to) {
			continue
		}
		waits = append(waits, s.wait)
		if s.told {
			told++
		}
		if s.wait > 200*time.Millisecond {
			slow++
		}
		if s.status == "to the primary" {
			away++
		}
		statuses[s.status]++
	}
	var saves []time.Duration
	for index, began := range l.savedAt {
		if !began.Before(from) && !began.After(to) {
			saves = append(saves, l.saves[index])
		}
	}
	l.notes.add("%s: %.1f s, log %s (%.1f MB/s); behind in bytes: middle %s, 95 of 100 %s, most %s; behind in time: %s; searches %d, waits: %s; not there after 5 ms %d, after 200 ms %d, after 1 s %d; answers %v; saves: %s",
		name, took, megabytes(last.flushed-first.flushed), float64(last.flushed-first.flushed)/1e6/max(took, 0.001), part(0.5), part(0.95), part(1), spread(behind), len(waits), spread(waits), told, slow, away, statuses, spread(saves))
}

func (l *lagTrial) record(standby *standbyServer) {
	for _, name := range []string{"pg_buffercache", "pg_prewarm"} {
		if err := l.long("create extension if not exists " + name); err != nil {
			l.notes.add("create %s: %v", name, err)
			return
		}
	}
	const index = "search_items_bm25"
	held := func(when string) {
		began := time.Now()
		counts := l.text(l.standby, `select count(*) filter (where relfilenode = pg_relation_filenode($1::text::regclass)) || ' of ' || pg_relation_size($1::text::regclass) / 8192 || ' blocks in ' || count(*) || ' buffers' from pg_buffercache`, index)
		l.notes.add("%s: pg_buffercache on the standby says %s, in %s; the standby's start %s", when, counts, time.Since(began).Round(100*time.Microsecond), l.text(l.standby, `select pg_postmaster_start_time()::text`))
	}
	warm := func(when string) {
		began := time.Now()
		blocks := l.text(l.standby, `select pg_prewarm($1::text::regclass)::text`, index)
		l.notes.add("%s: pg_prewarm on the standby read %s blocks in %s", when, blocks, time.Since(began).Round(100*time.Microsecond))
	}
	if err := awaitReplay(testwait.Context(l.t), l.primary.Pool, l.watch.Pool, l.text(l.primary, `select pg_current_wal_flush_lsn()::text`)); err != nil {
		l.t.Fatal(err)
	}
	held("after the trial")
	standby.stop(l.t)
	standby.start(l.t)
	l.standby = standby.open(l.t, nil)
	held("after a restart of the standby")
	warm("the first time")
	held("after it")
	warm("the second time")
	l.notes.add("an eviction on the standby: %s", l.text(l.standby, `select e::text from pg_buffercache_evict_relation($1::text::regclass) e`, index))
	held("after the eviction")
}

func TestTrialOfTheLagDuringAJoin(t *testing.T) {
	// Not parallel: a second test on the machine changes the times that this trial reads.
	notes := &trialNotes{}
	defer func() { t.Errorf("THE NOTES\n%s", strings.Join(*notes, "\n")) }()
	base := flushedStore(t)
	options := testserver.TestServerOptions{Store: base}
	options.SearchItemsWorkerRuns = true
	handler, _, _, served := testserver.NewRegisteredTestServer(t, options)
	for _, project := range []string{"HOME", "SIDE"} {
		apitest.CreateSuggestionProject(t, handler, project)
		apitest.CreateSearchIssue(t, handler, project, "Host thread", "")
	}
	apitest.DrainSearchItems(t, t.Context(), base)
	settings := []string{"fsync=on", "full_page_writes=on", "synchronous_commit=on", "shared_buffers=2GB", "max_wal_size=16GB", "maintenance_work_mem=512MB", "track_io_timing=on",
		"log_autovacuum_min_duration=0", "autovacuum_naptime=15s", "log_recovery_conflict_waits=on", "deadlock_timeout=100ms"}
	first := startStandby(t, base, settings...)
	l := &lagTrial{t: t, notes: notes, primary: first.open(t, nil)}
	if promoted := l.text(l.primary, `select pg_promote()::text`); promoted != "true" {
		t.Fatalf("make the first standby a primary: %s", promoted)
	}
	l.primary = first.open(t, nil)
	notes.add("extension's settings: %s", l.text(l.primary, `select string_agg(name || '=' || setting, ', ' order by name) from pg_settings where name like 'pg_textsearch.%'`))
	notes.add("extension's functions: %s", l.text(l.primary, `select string_agg(distinct oid::regprocedure::text, ', ') from pg_proc where proname like 'bm25%' and proname ~ 'compact|merge|spill|level|needs'`))
	for _, name := range []string{"pg_buffercache", "pg_prewarm"} {
		notes.add("extension %s at hand: %s", name, l.text(l.primary, `select count(*)::text from pg_available_extensions where name = $1`, name))
	}

	began := time.Now()
	l.comments(4000)
	notes.add("4,000 comments written by the worker in %s", time.Since(began).Round(time.Millisecond))
	for batch := range lagBatches {
		if time.Since(began) > lagSeedTime {
			notes.add("the seeding stopped after %d batches, for its time", batch)
			break
		}
		at := time.Now()
		l.seed(lagRows / lagBatches)
		filled := time.Since(at)
		l.writeOut()
		notes.add("batch %d: %d rows in %s, written out in %s; levels %s", batch+1, lagRows/lagBatches, filled.Round(time.Second), (time.Since(at) - filled).Round(100*time.Millisecond), l.levels())
	}
	if err := l.long(`analyze search_items`); err != nil {
		notes.add("analyze: %v", err)
	}
	notes.add("rows %s; %s", l.text(l.primary, `select count(*)::text from search_items`), l.sizes())
	at := time.Now()
	second := startStandby(t, l.primary, settings...)
	notes.add("the copy of %s took %s", l.text(l.primary, `select pg_size_pretty(pg_database_size(current_database()))`), time.Since(at).Round(time.Second))
	l.standby, l.watch = second.open(t, nil), storetest.Reopened(t, l.primary, func(config *pgxpool.Config) {
		second.at(config.ConnConfig)
		config.ConnConfig.Tracer = nil
	})
	if out, err := exec.CommandContext(t.Context(), "df", "-h", second.data).CombinedOutput(); err == nil {
		notes.add("the disk: %s", strings.Join(strings.Fields(string(out)), " "))
	}
	if out, err := exec.CommandContext(t.Context(), "nproc").CombinedOutput(); err == nil {
		notes.add("processors: %s", strings.TrimSpace(string(out)))
	}
	served.Deps.Store = l.standby
	served.Deps.SearchOneKeywordList, served.Deps.SearchOneListRestricted = true, true
	ask := func() string {
		response := apitest.ServeSearch(handler, apitest.SearchAs("/api/v1/search?keywords_only=true&limit=50&q="+url.QueryEscape("aurora tidewater"), "alice", ""))
		return fmt.Sprint(response.Code)
	}
	for range 5 {
		notes.add("a search on the standby before the writes: %s", ask())
	}

	ctx, stop := context.WithCancel(t.Context())
	var beside sync.WaitGroup
	beside.Go(func() { l.sampling(ctx) })
	beside.Go(func() { l.saving(ctx) })
	beside.Go(func() { l.searching(ctx, ask) })
	conflicts := func() string {
		return l.text(l.watch, `select concat_ws(', ', 'snapshot ' || confl_snapshot, 'lock ' || confl_lock, 'bufferpin ' || confl_bufferpin, 'deadlock ' || confl_deadlock) from pg_stat_database_conflicts where datname = current_database()`)
	}
	phase := func(name string, run func()) {
		from, before := time.Now(), conflicts()
		run()
		defer func() {
			if after := conflicts(); after != before {
				notes.add("conflicts on the standby, %s: from %s to %s", name, before, after)
			}
		}()
		to := time.Now()
		l.report(name, from, to)
		testwait.Span(t, 3*time.Second, "the standby's way back is read by its position alone")
		l.report("the 3 s after "+name, to, time.Now())
	}
	phase("saves alone", func() { testwait.Span(t, 30*time.Second, "saves run beside the samples for a time") })
	names, err := l.primary.SearchIndexNames(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	steps := func(when string) {
		for _, name := range names {
			for ran := true; ran; {
				phase(when+", a step of "+name, func() {
					step, err := l.primary.CompactSearchIndex(t.Context(), name)
					ran = err == nil && step.Ran
					l.mu.Lock()
					notes.add("a step of %s: ran %t in %s, levels %v to %v, %v", name, step.Ran, step.Took.Round(time.Millisecond), step.LevelsBefore, step.Levels, err)
					l.mu.Unlock()
				})
			}
		}
	}
	steps("the first steps")
	besideTheLoop := func(rows int) {
		looping, end := context.WithCancel(t.Context())
		var loop sync.WaitGroup
		loop.Go(func() { search.RunSearchIndexCompaction(looping, l.primary) })
		l.comments(rows)
		end()
		loop.Wait()
		notes.add("notes left in search_items_unwritten: %s", l.text(l.primary, `select count(*)::text from search_items_unwritten`))
	}
	phase("50,000 more rows by the worker, with the server's loop", func() { besideTheLoop(50_000) })
	for _, sql := range []string{`alter system set hot_standby_feedback = on`, `select pg_reload_conf()`} {
		if _, err := l.watch.Pool.Exec(t.Context(), sql); err != nil {
			notes.add("%s: %v", sql, err)
		}
	}
	testwait.Span(t, 15*time.Second, "the primary hears the standby's oldest snapshot within its status interval")
	notes.add("hot_standby_feedback on the standby is %s; the primary knows the standby's oldest snapshot: %s", l.text(l.watch, `show hot_standby_feedback`), l.text(l.primary, `select string_agg(coalesce(backend_xmin::text, 'none'), ', ') from pg_stat_replication`))
	phase("50,000 more rows by the worker, with the server's loop and hot_standby_feedback", func() { besideTheLoop(50_000) })
	phase("their write-out", l.writeOut)
	steps("after the write-out")
	for _, name := range []string{"search_items_bm25", "search_items_comment_bm25"} {
		if !slices.Contains(names, name) {
			for _, other := range names {
				if strings.Contains(other, "comment") {
					name = other
				}
			}
		}
		phase("one join of the whole of "+name, func() {
			at := time.Now()
			err := l.long(`select bm25_force_merge($1::text)`, name)
			l.mu.Lock()
			notes.add("the join of the whole of %s took %s: %v", name, time.Since(at).Round(time.Millisecond), err)
			l.mu.Unlock()
		})
	}
	steps("after the joins of the whole")
	phase("a vacuum of search_items", func() {
		if _, err := l.primary.Pool.Exec(t.Context(), `vacuum search_items`); err != nil {
			notes.add("vacuum: %v", err)
		}
	})
	stop()
	beside.Wait()
	notes.add("at the end: %s; levels %s", l.sizes(), l.levels())
	refused, waiting := map[string]int{}, false
	file := regexp.MustCompile(`for (\S+?):.*?rel \d+/\d+/(\d+)`)
	for line := range strings.SplitSeq(second.server.Output.String(), "\n") {
		for _, level := range []string{"ERROR:  ", "FATAL:  ", "DETAIL:  "} {
			if _, text, found := strings.Cut(line, level); found && !strings.Contains(text, "INSERT in a read-only") && !strings.Contains(text, "Conflicting process") {
				refused[level+text]++
			}
		}
		if _, text, found := strings.Cut(line, "recovery still waiting after "); found {
			waiting = true
			_, kind, _ := strings.Cut(text, ": ")
			refused["replay waits: "+kind]++
		}
		if _, text, found := strings.Cut(line, "WAL redo at "); found && waiting {
			waiting = false
			if at := file.FindStringSubmatch(text); at != nil {
				refused[fmt.Sprintf("replay waits at %s of %s", at[1], l.text(l.standby, `select coalesce(pg_filenode_relation(0, $1::text::oid)::text, $1::text)`, at[2]))]++
			} else {
				refused["replay waits at "+text]++
			}
		}
	}
	for line := range strings.SplitSeq(first.server.Output.String(), "\n") {
		if strings.Contains(line, "automatic vacuum of table") {
			notes.add("the primary: %.200s", line)
		}
	}
	for _, line := range slices.Sorted(maps.Keys(refused)) {
		notes.add("the standby said %d times: %.200s", refused[line], line)
	}
	l.record(second)
	if errors.Is(t.Context().Err(), context.Canceled) {
		notes.add("the trial was cut off")
	}
}
