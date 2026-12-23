package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	sessionTitlesScaleMinEvents = 1_500_000
	// The four migrations and fill have 60 s of the deployer's 90 s health wait.
	sessionTitlesScaleBound    = 60 * time.Second
	sessionTitlesScaleIssues   = 15_000
	sessionTitlesScaleProjects = 22
	sessionTitlesScaleBatch    = 100_000
	sessionTitlesLastVersion   = 20261117100016
)

var sessionTitlesSliceVersions = []int{20261117100008, 20261117100010, 20261117100015, sessionTitlesLastVersion}

type scaleInputs struct {
	newest, floor, load int64
	sessions            []int
	node                string
}

func parseScaleInputs(newestArg, sessionsArg, loadArg string) (scaleInputs, error) {
	newest, err := strconv.ParseInt(newestArg, 10, 64)
	if err != nil || newest <= 0 {
		return scaleInputs{}, fmt.Errorf("--newest-event-id must be production's newest event ID on the day of the run, read through GET /api/v1/events/log")
	}
	quarter := newest / 4
	if newest%4 != 0 {
		quarter++
	}
	if newest > math.MaxInt64-quarter {
		return scaleInputs{}, fmt.Errorf("--newest-event-id is too large to compute the event floor")
	}
	floor := max(sessionTitlesScaleMinEvents, newest+quarter)
	load := floor
	if loadArg != "" {
		load, err = strconv.ParseInt(loadArg, 10, 64)
		if err != nil || load <= 0 {
			return scaleInputs{}, fmt.Errorf("--load must be an event count above 0")
		}
	}
	fields := strings.Fields(sessionsArg)
	if len(fields) == 0 {
		return scaleInputs{}, fmt.Errorf("--sessions must contain at least one session count above 0")
	}
	sessions := make([]int, len(fields))
	for i, field := range fields {
		count, err := strconv.Atoi(field)
		if err != nil || count <= 0 {
			return scaleInputs{}, fmt.Errorf("--sessions holds %q: want space-separated session counts above 0", field)
		}
		sessions[i] = count
	}
	return scaleInputs{newest: newest, floor: floor, load: load, sessions: sessions}, nil
}

func measureSessionTitles(ctx context.Context, stdout io.Writer, server url.URL, scale scaleInputs) error {
	if err := printServerSettings(ctx, stdout, server); err != nil {
		return err
	}
	var failures []error
	for _, sessions := range scale.sessions {
		err := withDatabase(ctx, server, "dispatch_titles_scale", func(database *store.Store) error {
			return runSessionTitlesScale(ctx, stdout, database, scale, sessions)
		})
		if err != nil {
			failures = append(failures, fmt.Errorf("%d sessions: %w", sessions, err))
		}
	}
	return errors.Join(failures...)
}

func printServerSettings(ctx context.Context, stdout io.Writer, server url.URL) error {
	conn, err := connectAdmin(ctx, server)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(ctx) }()
	var version string
	if err := conn.QueryRow(ctx, `select version()`).Scan(&version); err != nil {
		return fmt.Errorf("read the PostgreSQL version: %w", err)
	}
	fmt.Fprintln(stdout, version)
	rows, err := conn.Query(ctx, `select name || ' = ' || current_setting(name) from pg_settings
		where name in ('shared_buffers', 'work_mem', 'maintenance_work_mem', 'effective_cache_size', 'fsync', 'synchronous_commit',
		               'full_page_writes', 'wal_level', 'max_wal_size', 'jit', 'max_parallel_workers_per_gather')
		order by name`)
	if err != nil {
		return fmt.Errorf("read PostgreSQL settings: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var setting string
		if err := rows.Scan(&setting); err != nil {
			return fmt.Errorf("read a PostgreSQL setting: %w", err)
		}
		fmt.Fprintln(stdout, setting)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read PostgreSQL settings: %w", err)
	}
	return nil
}

// runSessionTitlesScale builds the store as it stood before the release that carries
// session_titles. It times that release's four migrations and the fill, without applying any
// later migration.
func runSessionTitlesScale(ctx context.Context, stdout io.Writer, database *store.Store, scale scaleInputs, sessions int) error {
	started := time.Now()
	if err := migrateFixture(ctx, database, sessionTitlesLastVersion, sessionTitlesSliceVersions); err != nil {
		return fmt.Errorf("prepare the schema before the session_titles release: %w", err)
	}
	fmt.Fprintf(stdout, "migrated every shipped migration up to %d but the slice's four in %s\n", sessionTitlesLastVersion, time.Since(started).Round(time.Millisecond))

	started = time.Now()
	if err := writeSessionTitlesScaleStore(ctx, database, scale.load, sessions); err != nil {
		return err
	}
	fmt.Fprintf(stdout, "wrote %d issues and %d events over %d sessions in %s\n", sessionTitlesScaleIssues, scale.load, sessions, time.Since(started).Round(time.Millisecond))

	// Put the tables in the state autovacuum leaves them in, then write them to disk.
	started = time.Now()
	for _, statement := range []string{`vacuum (analyze) events`, `vacuum (analyze) issues`, `checkpoint`} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	fmt.Fprintf(stdout, "vacuumed, analyzed and checkpointed in %s\n", time.Since(started).Round(time.Millisecond))

	var events, heapBytes, toastBytes, payloadBytes, payloadStored int64
	if err := database.Pool.QueryRow(ctx, `
		select count(*), pg_relation_size('events'),
		       (select coalesce(pg_total_relation_size(nullif(reltoastrelid, 0)), 0) from pg_class where oid = 'events'::regclass),
		       coalesce(avg(octet_length(payload::text)), 0)::bigint, coalesce(avg(pg_column_size(payload)), 0)::bigint
		from events
	`).Scan(&events, &heapBytes, &toastBytes, &payloadBytes, &payloadStored); err != nil {
		return fmt.Errorf("count the events: %w", err)
	}
	applied, err := titlesSliceVersionsApplied(ctx, database)
	if err != nil {
		return err
	}
	if applied != 0 {
		return fmt.Errorf("%d of the slice's migrations are applied before the span; want none", applied)
	}

	spanStart := time.Now()
	if err := database.MigrateThrough(ctx, sessionTitlesLastVersion); err != nil {
		return fmt.Errorf("Migrate: %w", err)
	}
	migrated := time.Since(spanStart)
	written, err := database.FillSessionTitles(ctx)
	if err != nil {
		return fmt.Errorf("FillSessionTitles: %w", err)
	}
	span := time.Since(spanStart)
	fill := span - migrated

	var stored int
	var owed bool
	if err := database.Pool.QueryRow(ctx, `
		select (select count(*) from session_titles), exists(select 1 from session_titles_backfill)
	`).Scan(&stored, &owed); err != nil {
		return fmt.Errorf("count session_titles: %w", err)
	}
	applied, err = titlesSliceVersionsApplied(ctx, database)
	if err != nil {
		return err
	}
	var version string
	if err := database.Pool.QueryRow(ctx, `select current_setting('server_version')`).Scan(&version); err != nil {
		return fmt.Errorf("read the PostgreSQL server version: %w", err)
	}

	verdict := "PASS"
	var failures []error
	if events < scale.floor {
		failures = append(failures, fmt.Errorf("the store holds %d events, fewer than R4's floor of %d", events, scale.floor))
	}
	if applied != len(sessionTitlesSliceVersions) {
		failures = append(failures, fmt.Errorf("Migrate applied %d of the slice's %d migrations", applied, len(sessionTitlesSliceVersions)))
	}
	if stored != sessions || int(written) != sessions || owed {
		failures = append(failures, fmt.Errorf("the fill wrote %d rows and session_titles holds %d of %d sessions, its progress row left: %t",
			written, stored, sessions, owed))
	}
	if span > sessionTitlesScaleBound {
		failures = append(failures, fmt.Errorf("the span took %s, longer than R4's %s", span.Round(time.Millisecond), sessionTitlesScaleBound))
	}
	if len(failures) > 0 {
		verdict = "FAIL"
	}
	fmt.Fprintf(stdout, "session-titles-scale: %s: node %s, %d CPUs, PostgreSQL %s; production's newest event id %d, floor %d; "+
		"events %d (heap %d MiB, TOAST %d MiB, payload %d bytes as text and %d stored, on average), sessions %d, issues %d; "+
		"migrations %.3f s, fill %.3f s, span %.3f s of %s, margin %.3f s\n",
		verdict, cmp.Or(scale.node, "unknown"), runtime.NumCPU(), version, scale.newest, scale.floor,
		events, heapBytes>>20, toastBytes>>20, payloadBytes, payloadStored, sessions, sessionTitlesScaleIssues,
		migrated.Seconds(), fill.Seconds(), span.Seconds(), sessionTitlesScaleBound, (sessionTitlesScaleBound - span).Seconds())
	return errors.Join(failures...)
}

func titlesSliceVersionsApplied(ctx context.Context, database *store.Store) (int, error) {
	var applied int
	if err := database.Pool.QueryRow(ctx,
		`select count(*) from schema_migrations where version = any($1)`, sessionTitlesSliceVersions).Scan(&applied); err != nil {
		return 0, fmt.Errorf("read the slice's migrations from schema_migrations: %w", err)
	}
	return applied, nil
}

// writeSessionTitlesScaleStore writes events with a title and a payload about 1.7 KiB wide,
// just below the per-row limit at which Postgres moves it out of the heap. Titles change during
// each session, so the fill must find the newest one.
func writeSessionTitlesScaleStore(ctx context.Context, database *store.Store, load int64, sessions int) error {
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee)
		select 'SCALE' || p, 'Scale ' || p, 'alice' from generate_series(1, $1::int) p
	`, sessionTitlesScaleProjects); err != nil {
		return fmt.Errorf("write the projects: %w", err)
	}
	// The first 161 issues are open P0 issues, and the next 540 are done P0 issues.
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank, priority, status)
		select 'SCALE' || (n % $2::int + 1) || '-' || n, 'SCALE' || (n % $2::int + 1), n, 'Scale issue ' || n,
		       '{"kind":"user","id":"alice"}', lpad(n::text, 8, '0'),
		       case when n <= 701 then 0 else 2 end,
		       case when n between 162 and 701 then 'done' else 'todo' end
		from generate_series(1, $1::int) n
	`, sessionTitlesScaleIssues, sessionTitlesScaleProjects); err != nil {
		return fmt.Errorf("write the issues: %w", err)
	}
	for inserted := int64(0); inserted < load; {
		from, to := inserted+1, inserted+min(sessionTitlesScaleBatch, load-inserted)
		if _, err := database.Pool.Exec(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify, published_at, created_at)
			select 'SCALE' || ((n - 1) % $3::int + 1) % $4::int + 1 || '-' || ((n - 1) % $3::int + 1),
			       (n - 1) / $3::int + 1,
			       'comment.created',
			       jsonb_build_object('kind', 'session', 'id', 'ses_scale_' || lpad(((n - 1) % $5::int)::text, 6, '0'),
			                          'origin', jsonb_build_object('session_title',
			                              'Scale session ' || ((n - 1) % $5::int) || ' title ' || ((n - 1) / $5::int / 7))),
			       jsonb_build_object('comment_id', md5(n::text), 'issue_key', 'SCALE-' || n, 'mentions', '[]'::jsonb,
			                          'body', (select string_agg(md5(n::text || ':' || i), '') from generate_series(1, 50) i)),
			       false,
			       now() - make_interval(secs => ($6::bigint - n)::double precision),
			       now() - make_interval(secs => ($6::bigint - n)::double precision)
			from generate_series($1::bigint, $2::bigint) n
			order by n
		`, from, to, sessionTitlesScaleIssues, sessionTitlesScaleProjects, sessions, load); err != nil {
			return fmt.Errorf("write events %d to %d: %w", from, to, err)
		}
		inserted = to
	}
	return nil
}
