package owedmeasure

import (
	"context"
	"fmt"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) { os.Exit(storetest.Main(m)) }

const owedRead = `select exists (select 1 ` + `
	from artifact_versions v
	left join public.artifact_version_forms f on f.version_id = v.id
	where f.task_run_starts is null
	  and coalesce(octet_length(v.markdown), f.text_length, 0) > 0
	  and not exists (select from public.task_run_starts_fill_unreadable u where u.version_id = v.id)` + `)`

const pendingRead = `
		select exists (
			select 1 from artifact_versions v
			left join public.artifact_version_forms f on f.version_id = v.id
			where f.task_run_starts is null
			  and coalesce(octet_length(v.markdown), f.text_length, 0) > 0
		)`

const lastDocument = 126549

var settingNames = []string{
	"server_version", "shared_buffers", "effective_cache_size", "maintenance_work_mem", "work_mem",
	"hash_mem_multiplier", "max_parallel_workers_per_gather", "max_parallel_workers", "max_worker_processes",
	"parallel_setup_cost", "parallel_tuple_cost", "min_parallel_table_scan_size", "jit", "fsync",
	"synchronous_commit", "full_page_writes", "random_page_cost", "seq_page_cost", "effective_io_concurrency",
	"synchronize_seqscans", "default_toast_compression", "statement_timeout", "track_io_timing", "huge_pages",
	"max_wal_size", "autovacuum",
}

const cachedSQL = `
	select c.relname, count(*) as buffers
	from pg_buffercache b join pg_class c on b.relfilenode = pg_relation_filenode(c.oid)
	where b.reldatabase = (select oid from pg_database where datname = current_database())
	  and c.relname in ('artifact_versions', 'artifact_versions_pkey', 'artifact_version_forms',
	                    'artifact_version_forms_pkey', 'task_run_starts_fill_unreadable',
	                    'task_run_starts_fill_unreadable_pkey')
	group by c.relname order by c.relname`

var (
	executionTime = regexp.MustCompile(`Execution Time: ([0-9.]+) ms`)
	planningTime  = regexp.MustCompile(`Planning Time: ([0-9.]+) ms`)
)

type harness struct {
	t       *testing.T
	ctx     context.Context
	conn    *pgxpool.Conn
	summary []string
}

func TestOwedReadMeasure(t *testing.T) {
	if os.Getenv("OWED_READ_MEASURE") != "1" {
		t.Skip("OWED_READ_MEASURE=1 runs the measurement")
	}
	db := storetest.Open(t)
	ctx := t.Context()
	conn, err := db.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	h := &harness{t: t, ctx: ctx, conn: conn}
	began := time.Now()

	h.exec("no statement timeout", `set statement_timeout = 0`)
	h.table("server", `select version(), current_database(), current_user, pg_backend_pid()`)
	h.table("settings", `select name, setting, unit, source from pg_settings where name = any($1::text[]) order by name`, settingNames)

	h.build()
	h.check()

	h.exec("vacuum analyze", `vacuum (analyze) artifact_versions, artifact_version_forms, task_run_starts_fill_unreadable, artifacts, projects`)
	h.exec("checkpoint", `checkpoint`)
	h.sizes()

	h.owed("state 1", false)
	h.cached("state 1 before run 1")
	h.runs("state 1 owed", owedRead, false)
	h.exec("serial", `set max_parallel_workers_per_gather = 0`)
	h.runs("state 1 owed serial", owedRead, false)
	h.exec("parallel default", `reset max_parallel_workers_per_gather`)
	h.cold()
	h.runs("state 1 main pending", pendingRead, false)

	h.exec("replica for the late write", `set session_replication_role = replica`)
	late := h.text(`
		insert into artifact_versions (artifact_id, number, markdown, created_at)
		select d.artifact_id, d.n + 1, p.body, now() from docs d join pool p on p.i = 0 where d.d = $1
		returning id::text`, lastDocument)
	h.exec("E1 late form row with no value", `insert into artifact_version_forms (version_id, schema_version) values ($1::text::uuid, 1)`, late)
	h.exec("default replication", `set session_replication_role = default`)
	h.positions("E1", late)
	h.owed("E1", true)
	h.runs("state 2 E1 late version, form row without value", owedRead, true)

	h.exec("E2 drop the late form row", `delete from artifact_version_forms where version_id = $1::text::uuid`, late)
	h.positions("E2", late)
	h.owed("E2", true)
	h.runs("state 2 E2 late version, no form row", owedRead, true)

	h.exec("replica for the deletes", `set session_replication_role = replica`)
	h.exec("delete the late version", `delete from artifact_versions where id = $1::text::uuid`, late)
	h.exec("delete the spare form rows", `delete from artifact_version_forms f where not exists (select from artifact_versions v where v.id = f.version_id)`)
	h.exec("default replication", `set session_replication_role = default`)
	h.exec("vacuum", `vacuum artifact_versions, artifact_version_forms`)
	h.owed("state 1 again", false)
	first := h.text(`select id::text from artifact_versions where ctid = '(0,1)'::tid`)
	h.positions("S1 before", first)
	h.exec("S1 first version's value to null", `update artifact_version_forms set task_run_starts = null where version_id = $1::text::uuid`, first)
	h.positions("S1", first)
	h.owed("S1", true)
	h.runs("state 2 S1 first version, form row without value", owedRead, true)

	fmt.Printf("=== SUMMARY (whole test %s)\n%s\n=== END SUMMARY\n", time.Since(began).Round(time.Second), strings.Join(h.summary, "\n"))
}

func (h *harness) build() {
	h.exec("replica", `set session_replication_role = replica`)
	h.exec("build work_mem", `set work_mem = '256MB'`)
	h.exec("project", `insert into projects (key, name, default_assignee) values ('SYN', 'SYN', 'synthetic@d.example')`)
	h.exec("text pool", `
		create temp table pool as
		select i, left(string_agg(md5(i::text || ':' || j::text), '' order by j), 4140) as body
		from generate_series(0, 999) i, generate_series(1, 130) j group by i`)
	h.exec("text pool key", `alter table pool add primary key (i)`)
	h.exec("documents plan", `
		create temp table docs as
		select d, gen_random_uuid() as artifact_id,
		       case when d = 1 then 10055 when d <= 136 then 2000 when d <= 69405 then 6 else 5 end as n,
		       d between 137 and 13746 or d between 69406 and 85130 as plan
		from generate_series(1, 126549) d`)
	h.exec("documents plan key", `alter table docs add primary key (artifact_id)`)
	h.exec("analyze plans", `analyze pool, docs`)
	h.exec("artifacts", `
		insert into artifacts (id, project_key, slug, name, kind, created_by, ref_key, created_at)
		select artifact_id, 'SYN', 'doc-' || d, 'doc-' || d || '.md', 'doc', '{"kind":"user","id":"synthetic"}',
		       'SYN/doc-' || d, timestamptz '2026-06-01 00:00:00+00'
		from docs`)
	h.exec("versions", `
		insert into artifact_versions (artifact_id, number, markdown, created_at)
		select d.artifact_id, g.n,
		       case when d.plan and g.n >= 2
		            then left(':::plan_task{#t' || d.d || E' steps="tester"}\nCarry out step ' || g.n || E'.\n:::\n\n' || p.body, 4140)
		            else p.body end,
		       timestamptz '2026-06-01 00:00:00+00' + make_interval(mins => g.n, secs => d.d % 60)
		from docs d cross join lateral generate_series(1, d.n) g(n)
		join pool p on p.i = (d.d * 31 + g.n) % 1000`)
	h.exec("spare form rows", `insert into artifact_version_forms (version_id, schema_version, task_run_starts) select gen_random_uuid(), 1, '{}' from generate_series(1, 2)`)
	h.exec("forms", `
		insert into artifact_version_forms (version_id, schema_version, task_run_starts)
		select v.id, 1, case when d.plan and v.number >= 2 then jsonb_build_object('t' || d.d, 2) else '{}'::jsonb end
		from artifact_versions v join docs d on d.artifact_id = v.artifact_id
		order by v.ctid`)
	h.exec("reset work_mem", `reset work_mem`)
	h.exec("default replication", `set session_replication_role = default`)
}

func (h *harness) check() {
	h.table("versions", `
		select count(*) as versions, count(*) filter (where markdown is not null) as with_text,
		       min(octet_length(markdown)) as min_bytes, max(octet_length(markdown)) as max_bytes,
		       sum(octet_length(markdown)::bigint) as text_bytes
		from artifact_versions`)
	h.table("documents", `
		select count(*) as documents, max(c) as longest, sum(c::bigint * (c - 1) / 2) as earlier_version_pairs
		from (select count(*) as c from artifact_versions group by artifact_id) s`)
	h.table("artifacts", `select kind, count(*) from artifacts group by kind`)
	h.table("plan histories", `
		select count(distinct artifact_id) as plan_documents, count(*) as task_versions
		from artifact_versions where left(markdown, 13) = ':::plan_task{'`)
	h.table("forms", `
		select count(*) as forms, count(*) filter (where task_run_starts is null) as no_value,
		       count(*) filter (where task_run_starts = '{}') as empty_value,
		       count(*) filter (where task_run_starts <> '{}') as task_value,
		       count(*) filter (where text_form is not null) as deltas
		from artifact_version_forms`)
	h.table("form rows of no version", `
		select count(*) from artifact_version_forms f
		where not exists (select from artifact_versions v where v.id = f.version_id)`)
	h.table("versions without a form row", `
		select count(*) from artifact_versions v
		where not exists (select from artifact_version_forms f where f.version_id = v.id)`)
	h.table("unreadable", `select count(*) from task_run_starts_fill_unreadable`)
	h.table("text storage sample (1% of pages)", `
		select coalesce(pg_column_compression(markdown), 'none') as compression, count(*),
		       avg(pg_column_size(markdown))::int as stored_bytes
		from artifact_versions tablesample system (1) repeatable (7) group by 1`)
}

func (h *harness) sizes() {
	h.table("sizes", `
		select c.relname, c.relpages, c.reltuples::bigint as reltuples, pg_relation_size(c.oid) as heap_bytes,
		       pg_size_pretty(pg_relation_size(c.oid)) as heap,
		       case when c.reltoastrelid <> 0 then pg_size_pretty(pg_total_relation_size(c.reltoastrelid)) end as toast_with_index,
		       pg_size_pretty(pg_indexes_size(c.oid)) as indexes, pg_size_pretty(pg_total_relation_size(c.oid)) as total
		from pg_class c
		where c.oid = any(array['artifact_versions', 'artifact_version_forms', 'task_run_starts_fill_unreadable', 'artifacts']::regclass[])
		order by c.relname`)
	h.table("indexes", `
		select i.indrelid::regclass as relation, i.indexrelid::regclass as index, pg_size_pretty(pg_relation_size(i.indexrelid)) as size
		from pg_index i
		where i.indrelid = any(array['artifact_versions', 'artifact_version_forms', 'task_run_starts_fill_unreadable']::regclass[])
		order by 1, 2`)
	h.table("database", `select pg_size_pretty(pg_database_size(current_database())) as size`)
	h.table("table stats", `
		select relname, n_live_tup, n_dead_tup, last_vacuum, last_analyze, last_autovacuum, last_autoanalyze
		from pg_stat_user_tables
		where relname in ('artifact_versions', 'artifact_version_forms', 'task_run_starts_fill_unreadable', 'artifacts')
		order by relname`)
}

func (h *harness) cold() {
	if _, err := h.conn.Exec(h.ctx, `create extension if not exists pg_buffercache`); err != nil {
		fmt.Printf("COLD unavailable: create extension pg_buffercache: %v\n", err)
		return
	}
	if h.text(`select exists (select from pg_proc where proname = 'pg_buffercache_evict')::text`) != "true" {
		fmt.Println("COLD unavailable: this server has no pg_buffercache_evict")
		return
	}
	h.exec("checkpoint before eviction", `checkpoint`)
	h.cached("before eviction")
	h.table("eviction", `
		select count(*) as buffers, count(*) filter (where (pg_buffercache_evict(bufferid)) is not null) as evict_calls
		from pg_buffercache where reldatabase = (select oid from pg_database where datname = current_database())`)
	h.cached("after eviction")
	h.exec("io timing on", `set track_io_timing = on`)
	h.explain("state 1 owed cold (shared buffers evicted, OS page cache kept, track_io_timing on)", owedRead)
	h.exec("io timing default", `reset track_io_timing`)
	h.cached("after the cold run")
}

func (h *harness) cached(label string) {
	if h.text(`select exists (select from pg_extension where extname = 'pg_buffercache')::text`) != "true" {
		if _, err := h.conn.Exec(h.ctx, `create extension if not exists pg_buffercache`); err != nil {
			fmt.Printf("CACHED %s unavailable: %v\n", label, err)
			return
		}
	}
	h.table("cached buffers "+label, cachedSQL)
}

func (h *harness) runs(label, query string, want bool) {
	h.t.Helper()
	for i := 1; i <= 3; i++ {
		h.explain(fmt.Sprintf("%s run %d", label, i), query)
	}
	for i := 1; i <= 3; i++ {
		began := time.Now()
		var got bool
		if err := h.conn.QueryRow(h.ctx, query).Scan(&got); err != nil {
			h.t.Fatalf("%s plain run %d: %v", label, i, err)
		}
		took := time.Since(began)
		if got != want {
			h.t.Fatalf("%s plain run %d answered %t, want %t", label, i, got, want)
		}
		line := fmt.Sprintf("%s plain run %d\twall %.1f ms\tanswered %t", label, i, float64(took.Microseconds())/1000, got)
		fmt.Println("WALL " + line)
		h.summary = append(h.summary, line)
	}
}

func (h *harness) explain(label, query string) {
	h.t.Helper()
	rows, err := h.conn.Query(h.ctx, "explain (analyze, buffers) "+query, pgx.QueryExecModeSimpleProtocol)
	if err != nil {
		h.t.Fatalf("explain %s: %v", label, err)
	}
	var lines []string
	for rows.Next() {
		lines = append(lines, string(rows.RawValues()[0]))
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		h.t.Fatalf("explain %s: %v", label, err)
	}
	plan := strings.Join(lines, "\n")
	fmt.Printf("=== PLAN %s\n%s\n=== END PLAN %s\n", label, plan, label)
	execution, planning := "?", "?"
	if m := executionTime.FindStringSubmatch(plan); m != nil {
		execution = m[1]
	}
	if m := planningTime.FindStringSubmatch(plan); m != nil {
		planning = m[1]
	}
	h.summary = append(h.summary, fmt.Sprintf("%s\texecution %s ms\tplanning %s ms", label, execution, planning))
}

func (h *harness) owed(label string, want bool) {
	h.t.Helper()
	got, err := store.TaskRunStartsOwed(h.ctx, h.conn)
	if err != nil {
		h.t.Fatalf("%s: %v", label, err)
	}
	if got != want {
		h.t.Fatalf("%s: store.TaskRunStartsOwed = %t, want %t", label, got, want)
	}
	fmt.Printf("CHECK %s: store.TaskRunStartsOwed = %t\n", label, got)
}

func (h *harness) positions(label, versionID string) {
	h.table("positions "+label, `
		select 'artifact_versions' as relation, v.ctid::text as ctid, (v.ctid::text::point)[0]::bigint as block,
		       pg_relation_size('artifact_versions') / 8192 as pages
		from artifact_versions v where v.id = $1::text::uuid
		union all
		select 'artifact_version_forms', f.ctid::text, (f.ctid::text::point)[0]::bigint,
		       pg_relation_size('artifact_version_forms') / 8192
		from artifact_version_forms f where f.version_id = $1::text::uuid`, versionID)
}

func (h *harness) exec(what, sql string, args ...any) {
	h.t.Helper()
	began := time.Now()
	tag, err := h.conn.Exec(h.ctx, sql, args...)
	if err != nil {
		h.t.Fatalf("%s: %v", what, err)
	}
	fmt.Printf("STEP %s: %s in %s\n", what, tag, time.Since(began).Round(time.Millisecond))
}

func (h *harness) text(sql string, args ...any) string {
	h.t.Helper()
	var value string
	if err := h.conn.QueryRow(h.ctx, sql, append([]any{pgx.QueryExecModeSimpleProtocol}, args...)...).Scan(&value); err != nil {
		h.t.Fatalf("%s: %v", sql, err)
	}
	return value
}

func (h *harness) table(what, sql string, args ...any) {
	h.t.Helper()
	rows, err := h.conn.Query(h.ctx, sql, append([]any{pgx.QueryExecModeSimpleProtocol}, args...)...)
	if err != nil {
		h.t.Fatalf("%s: %v", what, err)
	}
	defer rows.Close()
	var names []string
	for _, field := range rows.FieldDescriptions() {
		names = append(names, field.Name)
	}
	fmt.Printf("=== TABLE %s\n%s\n", what, strings.Join(names, "\t"))
	for rows.Next() {
		var cells []string
		for _, raw := range rows.RawValues() {
			if raw == nil {
				cells = append(cells, "NULL")
			} else {
				cells = append(cells, string(raw))
			}
		}
		fmt.Println(strings.Join(cells, "\t"))
	}
	if err := rows.Err(); err != nil {
		h.t.Fatalf("%s: %v", what, err)
	}
	fmt.Printf("=== END TABLE %s\n", what)
}
