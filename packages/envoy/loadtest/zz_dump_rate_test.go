package main

import (
	"log"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestDumpRate(t *testing.T) {
	database := storetest.Open(t)
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, "set local session_replication_role = replica;"+rateRows)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(ctx, "analyze artifact_versions; analyze artifact_version_forms; analyze artifacts"); err != nil {
		t.Fatal(err)
	}
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	for _, workers := range []string{"0", "8"} {
		if _, err := conn.Exec(ctx, "set max_parallel_workers_per_gather = "+workers+"; set parallel_setup_cost = 0; set parallel_tuple_cost = 0; set min_parallel_table_scan_size = 0; set min_parallel_index_scan_size = 0"); err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		var n int64
		if err := conn.QueryRow(ctx, "select count(artifact_version_text(v.artifact_id, v.number)) from artifact_version_forms f join artifact_versions v on v.id = f.version_id where f.text_form is not null and v.markdown is null").Scan(&n); err != nil {
			t.Fatal(err)
		}
		t.Logf("rate: %d versions read with at most %s workers in %s", n, workers, time.Since(started))
	}
	started := time.Now()
	counts, err := countDump(ctx, database.Pool, nil, log.New(testWriter{t}, "", 0))
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("rate: the whole file with %d versions in %s", counts.UnreadableVersions.Read, time.Since(started))
	if _, err := conn.Exec(ctx, "set session_replication_role = replica; update artifact_version_forms f set delta = '[[0, 100000]]' from artifact_versions v where v.id = f.version_id and v.number = 1 and v.artifact_id = md5('perf7')::uuid"); err != nil {
		t.Fatal(err)
	}
	started = time.Now()
	if counts, err = countDump(ctx, database.Pool, nil, log.New(testWriter{t}, "", 0)); err != nil {
		t.Fatal(err)
	}
	t.Logf("rate: the whole file with %d versions and %d unreadable in %s", counts.UnreadableVersions.Read, counts.UnreadableVersions.Unreadable, time.Since(started))
	t.Fail()
}

const rateRows = `
insert into projects (key, name, default_assignee) values ('PERF', 'Perf', 'a') on conflict do nothing;
insert into artifacts (id, project_key, kind, name, slug, ref_key, created_by) select md5('perf' || a)::uuid, 'PERF', 'doc', 'Document', 'perf' || a, 'perf' || a, '{}' from generate_series(1, 1000) a;
create temp table body as select a, string_agg(md5(a || '.' || l) || ' ' || md5(l || '.' || a), E'\n' order by l) as body from generate_series(1, 1000) a, generate_series(1, 250) l group by a;
create temp table texts as select a, n, 'Revision ' || lpad(n::text, 8, '0') || E'\n' || body as t from body, generate_series(1, 20) n;
insert into artifact_versions (id, artifact_id, number, markdown) select md5('perf' || a || '/' || n)::uuid, md5('perf' || a)::uuid, n, case when n in (15, 20) then t end from texts;
insert into artifact_version_forms (version_id, text_form, delta_base, delta, text_sha256, text_length)
  select md5('perf' || a || '/' || n)::uuid, 2, n + 1, jsonb_build_array(jsonb_build_array(0, 9), lpad(n::text, 8, '0'), jsonb_build_array(17, 100), jsonb_build_array(117, 5000), jsonb_build_array(5117, octet_length(t) - 5117)), sha256(convert_to(t, 'UTF8')), octet_length(t) from texts where n not in (15, 20);
`
