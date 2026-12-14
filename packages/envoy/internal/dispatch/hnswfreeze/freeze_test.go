package hnswfreeze

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"slices"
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

// TestACutShortFirstPassStillLogsEveryRunLineAndItsInventory: a pass that read the catalog keeps
// R3's lines however it ends. The server's shutdown cancels the first pass while its VACUUM of
// cut_short waits for a lock; later_past, past the threshold too, still gets its run line, and the
// inventory comes last. The next pass logs no second inventory.
func TestACutShortFirstPassStillLogsEveryRunLineAndItsInventory(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	for _, name := range []string{"cut_short", "later_past"} {
		for _, sql := range []string{
			`create table ` + name + ` (embedding vector(3)) with (autovacuum_enabled=false)`,
			`insert into ` + name + ` values ('[1,0,0]')`,
			`create index on ` + name + ` using hnsw (embedding vector_cosine_ops)`,
		} {
			if _, err := db.Pool.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
		}
	}
	// Every HNSW heap past the threshold, in the pass's own order: the template's tables too.
	rows, err := db.Pool.Query(ctx, `select format('%I.%I', n.nspname, c.relname) from pg_class c
		join pg_namespace n on n.oid=c.relnamespace
		where age(c.relfrozenxid) > 1 and exists(select from pg_index i join pg_class idx on idx.oid=i.indexrelid
			join pg_am a on a.oid=idx.relam where i.indrelid=c.oid and a.amname='hnsw')
		order by n.nspname, c.relname`)
	if err != nil {
		t.Fatal(err)
	}
	past, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(past) < 2 || past[0] != "public.cut_short" || !slices.Contains(past, "public.later_past") {
		t.Fatalf("the fixture must put cut_short first and later_past after it, past the threshold: %v", past)
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `lock table cut_short in share update exclusive mode`); err != nil {
		t.Fatal(err)
	}
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Threshold: 1, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	pass, cancel := context.WithCancel(ctx)
	defer cancel()
	ended := make(chan struct{})
	go func() { w.Pass(pass); close(ended) }()
	testwait.Until(t, "the first pass's VACUUM queued on cut_short", func() (string, bool) {
		var queued bool
		if err := db.Pool.QueryRow(ctx, `select exists(select from pg_stat_activity a join pg_locks l on l.pid=a.pid
			where a.datname=current_database() and a.application_name=$1
			and l.relation='cut_short'::regclass and not l.granted)`, ApplicationName).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("queued=%t", queued), queued
	})
	cancel() // the server's shutdown
	<-ended
	first := output.String()
	var runs []string
	inventoryAfterRuns := false
	for line := range strings.Lines(first) {
		switch msg, _ := horizontest.Field(line, "msg"); msg {
		case "dispatch: HNSW freeze":
			table, _ := horizontest.Field(line, "table")
			if outcome, _ := horizontest.Field(line, "outcome"); outcome != "error" {
				t.Fatalf("the cut-short pass logged a run that did not fail on its ended context:\n%s", first)
			}
			if errText, _ := horizontest.Field(line, "error"); !strings.HasSuffix(errText, "context canceled") {
				t.Fatalf("a run after the cut must name the shutdown's error, got %q:\n%s", errText, first)
			}
			runs = append(runs, table)
		case "dispatch: HNSW freeze inventory":
			inventoryAfterRuns = len(runs) == len(past)
		}
	}
	if !slices.Equal(runs, past) {
		t.Fatalf("the cut-short pass logged run lines for %v, want one for each table past the threshold %v:\n%s", runs, past, first)
	}
	if !inventoryAfterRuns {
		t.Fatalf("the first pass read the catalog, was cut short and logged no inventory after its run lines:\n%s", first)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the cut-short pass's backend to end", func() (string, bool) {
		var left int
		if err := db.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname=current_database() and application_name=$1`, ApplicationName).Scan(&left); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("freeze sessions left=%d", left), left == 0
	})
	w.Pass(ctx)
	// cut_short itself may already be frozen: the cancelled VACUUM can still take the lock once the
	// transaction commits, before pgx's cancel lands. Any completed run shows the pass got past the
	// work lock and the catalog read.
	ran := false
	for line := range strings.Lines(output.String()[len(first):]) {
		ran = ran || (strings.Contains(line, `msg="dispatch: HNSW freeze" `) && strings.Contains(line, "outcome=done"))
	}
	if !ran {
		t.Fatalf("the second pass completed no run, so it did not reach the inventory block:\n%s", output.String()[len(first):])
	}
	if got := strings.Count(output.String(), `msg="dispatch: HNSW freeze inventory"`); got != 1 {
		t.Fatalf("want one inventory line across both passes, got %d:\n%s", got, output.String())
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
		if cutoff, _ := horizontest.Field(line, "cutoff"); cutoff != actual {
			t.Fatalf("catalog frozen xid %s did not reach the removable cutoff: %s", actual, line)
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

type vacuumEndKey struct{}

// afterVacuumTracer acts in pgx's synchronous end callback, after a real VACUUM succeeds
// but before Exec returns to vacuum's post-command guard.
type afterVacuumTracer struct {
	onVacuumEnd func(conn *pgx.Conn)
	fired       bool
	commandTag  string
	vacErr      error
}

func (t *afterVacuumTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, "VACUUM ") {
		return context.WithValue(ctx, vacuumEndKey{}, true)
	}
	return ctx
}

func (t *afterVacuumTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(vacuumEndKey{}) != true {
		return
	}
	t.vacErr = data.Err
	t.commandTag = data.CommandTag.String()
	if data.Err == nil && t.commandTag == "VACUUM" {
		t.fired = true
		t.onVacuumEnd(conn)
	}
}

func TestVacuumReturnsErrorWhenCanceledOrClosedAfterExec(t *testing.T) {
	t.Parallel()
	setupCtx := testwait.Context(t)
	db := storetest.Open(t)
	if _, err := db.Pool.Exec(setupCtx, `create table post_exec_race (id int)`); err != nil {
		t.Fatal(err)
	}
	var oid uint32
	if err := db.Pool.QueryRow(setupCtx, `select 'post_exec_race'::regclass::oid`).Scan(&oid); err != nil {
		t.Fatal(err)
	}
	target := table{Schema: "public", Name: "post_exec_race", OID: oid}

	t.Run("canceled", func(t *testing.T) {
		runCtx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		tracer := &afterVacuumTracer{onVacuumEnd: func(*pgx.Conn) { cancel() }}
		config := db.Pool.Config().ConnConfig
		config.Tracer = tracer
		conn, err := pgx.ConnectConfig(runCtx, config)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(context.Background())

		_, err = vacuum(runCtx, conn, target)
		if !tracer.fired {
			t.Fatalf("VACUUM did not complete successfully before cancellation (tag: %q, trace err: %v, vacuum err: %v)", tracer.commandTag, tracer.vacErr, err)
		}
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("vacuum error = %v, want context.Canceled", err)
		}
	})

	t.Run("closed", func(t *testing.T) {
		runCtx := testwait.Context(t)
		var closeErr error
		tracer := &afterVacuumTracer{onVacuumEnd: func(c *pgx.Conn) { closeErr = c.Close(context.Background()) }}
		config := db.Pool.Config().ConnConfig
		config.Tracer = tracer
		conn, err := pgx.ConnectConfig(runCtx, config)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close(context.Background())

		_, err = vacuum(runCtx, conn, target)
		if !tracer.fired {
			t.Fatalf("VACUUM did not complete successfully before close (tag: %q, trace err: %v, vacuum err: %v)", tracer.commandTag, tracer.vacErr, err)
		}
		if closeErr != nil {
			t.Fatalf("close connection after VACUUM: %v", closeErr)
		}
		if !errors.Is(err, net.ErrClosed) {
			t.Fatalf("vacuum error = %v, want net.ErrClosed", err)
		}
	})
}
