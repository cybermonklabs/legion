package hnswfreeze

import (
	"context"
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { storetest.SetDefaultParallel(); os.Exit(storetest.Main(m)) }

func TestAnOrphanVacuumBackendExcludesTheNextPass(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	for _, sql := range []string{`create table freeze_guard (embedding vector(3)) with (autovacuum_enabled=false)`, `insert into freeze_guard values ('[1,0,0]')`, `create index on freeze_guard using hnsw (embedding vector_cosine_ops)`} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	if _, err = conn.Exec(ctx, `select pg_advisory_lock($1,0)`, WorkNamespace); err != nil {
		t.Fatal(err)
	}
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Threshold: 1, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	w.Pass(ctx)
	if !strings.Contains(output.String(), "HNSW freeze work lock held; skipping pass") || strings.Contains(output.String(), "outcome=") || w.inventoried {
		t.Fatalf("orphan work lock was not a nonblocking skip: %s", output.String())
	}
	if _, err = conn.Exec(ctx, `select pg_advisory_unlock($1,0)`, WorkNamespace); err != nil {
		t.Fatal(err)
	}
	w.Pass(ctx)
	if !w.inventoried || !strings.Contains(output.String(), "outcome=done") {
		t.Fatalf("next ordinary pass did not run: %s", output.String())
	}
}

func TestVacuumRestoresItsTimeoutsAfterSuccessAndServerError(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	for _, sql := range []string{`create table timeout_heap (id int)`, `set lock_timeout='7s'`, `set statement_timeout='11s'`} {
		if _, err = conn.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var oid uint32
	if err = conn.QueryRow(ctx, `select 'timeout_heap'::regclass::oid`).Scan(&oid); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"timeout_heap", "missing_heap"} {
		_, err = vacuum(ctx, conn, table{Schema: "public", Name: name, OID: oid})
		if (name == "missing_heap") != (err != nil) {
			t.Fatalf("vacuum %s: %v", name, err)
		}
		var lock, statement string
		if err = conn.QueryRow(ctx, `select current_setting('lock_timeout'),current_setting('statement_timeout')`).Scan(&lock, &statement); err != nil {
			t.Fatal(err)
		}
		if lock != "7s" || statement != "11s" {
			t.Fatalf("after %s: lock=%s statement=%s", name, lock, statement)
		}
	}
}

func TestFreezeQuotesIdentifiersAndCapturesTheHeapNotItsToast(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	heap := pgx.Identifier{"freeze schema", `heap "quoted"`}.Sanitize()
	for _, sql := range []string{
		`create schema "freeze schema"`,
		`create table ` + heap + ` (id int, embedding vector(3), body text) with (autovacuum_enabled=false)`,
		`insert into ` + heap + ` select i,'[1,0,0]',
			(select string_agg(md5((i*1000+j)::text), '') from generate_series(1,200)j)
			from generate_series(1,20)i`,
		`create index on ` + heap + ` using hnsw (embedding vector_cosine_ops)`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Threshold: 1, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	w.Pass(ctx)
	if strings.Contains(output.String(), "outcome=error") || !strings.Contains(output.String(), "outcome=done") || !strings.Contains(output.String(), "index_scans=0") {
		t.Fatal(output.String())
	}
	var actual string
	if err := db.Pool.QueryRow(ctx, `select relfrozenxid::text from pg_class where oid=$1::regclass`, heap).Scan(&actual); err != nil {
		t.Fatal(err)
	}
	found := false
	for line := range strings.Lines(output.String()) {
		name, _ := horizontest.Field(line, "table")
		if name != heap {
			continue
		}
		found = true
		raw, _ := horizontest.Field(line, "verbose")
		prefix := `finished vacuuming "` + db.Pool.Config().ConnConfig.Database + `.freeze schema.heap "quoted"": index scans: 0`
		if !strings.HasPrefix(raw, prefix) {
			t.Fatalf("wrong heap summary: %s", line)
		}
		logged, _ := horizontest.Field(line, "relfrozenxid")
		if logged != actual {
			t.Fatalf("catalog frozen xid %s differs from heap log: %s", actual, line)
		}
	}
	if !found {
		t.Fatalf("no completed run for the quoted heap: %s", output.String())
	}
}

func TestAnUnchangedFreezeReportNeedsNoNewFrozenXID(t *testing.T) {
	t.Parallel()
	raw := "finished vacuuming \"db.public.heap\": index scans: 0\npages: 0 removed, 1 remain\nremovable cutoff: 785, which was 1 XIDs old when operation ended\n"
	report, err := parseReport(raw)
	if err != nil || report.cutoff != "785" || report.cutoffAge != 1 || report.reported != "" || report.scans != 0 {
		t.Fatalf("%+v, %v", report, err)
	}
	if _, err := parseReport("finished vacuuming a heap without its cutoff"); err == nil {
		t.Fatal("missing cutoff accepted")
	}
}

func TestAnEmptyCatalogLogsAnEmptyInventoryOnlyOnce(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	rows, err := db.Pool.Query(ctx, `select n.nspname, c.relname from pg_class c
		join pg_namespace n on n.oid=c.relnamespace join pg_am a on a.oid=c.relam
		where a.amname='hnsw'`)
	if err != nil {
		t.Fatal(err)
	}
	indexes, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pgx.Identifier, error) {
		var schema, name string
		err := row.Scan(&schema, &name)
		return pgx.Identifier{schema, name}, err
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, index := range indexes {
		if _, err := db.Pool.Exec(ctx, `drop index `+index.Sanitize()); err != nil {
			t.Fatal(err)
		}
	}
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	w.Pass(ctx)
	w.Pass(ctx)
	if strings.Count(output.String(), `msg="dispatch: HNSW freeze inventory"`) != 1 ||
		!strings.Contains(output.String(), "tables=[]") || strings.Contains(output.String(), "outcome=") {
		t.Fatalf("empty catalog must have one [] inventory and no vacuum run: %s", output.String())
	}
}
