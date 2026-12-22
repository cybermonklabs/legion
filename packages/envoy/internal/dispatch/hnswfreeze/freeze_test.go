package hnswfreeze

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/horizontest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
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
// its run lines, its oldest-relation line and its inventory however it ends. The server's shutdown
// cancels the first pass while its VACUUM of cut_short waits for a lock. Every relation past the
// threshold still gets its run line, in the pass's order: each one the pass reached before
// cut_short completed, and cut_short, later_past and every relation after them fail on the ended
// context. The oldest-relation line follows the last run line and the inventory comes last. The
// next pass logs its own oldest-relation line and no second inventory.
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
	// Every relation past the threshold, in the pass's own order: the template's and the catalogs'
	// too.
	rows, err := db.Pool.Query(ctx, `select name from (`+vacuumable+`) r where r.age > 1 order by r.nspname, r.relname`)
	if err != nil {
		t.Fatal(err)
	}
	past, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	cut := slices.Index(past, "public.cut_short")
	if cut < 0 || slices.Index(past, "public.later_past") <= cut {
		t.Fatalf("the fixture must put cut_short and then later_past past the threshold: %v", past)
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
			and l.relation='cut_short'::regclass and not l.granted)`, store.MaintenanceFreezeApplication).Scan(&queued); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("queued=%t", queued), queued
	})
	cancel() // the server's shutdown
	<-ended
	first := output.String()
	var runs []string
	oldestAfterRuns, inventoryAfterOldest := false, false
	for line := range strings.Lines(first) {
		switch msg := logField(line, "msg"); msg {
		case "dispatch: HNSW freeze":
			table := logField(line, "table")
			if oldestAfterRuns {
				t.Fatalf("a run line for %s follows the oldest-relation line:\n%s", table, first)
			}
			outcome := logField(line, "outcome")
			if len(runs) < cut && outcome != "done" {
				t.Fatalf("a run the pass reached before cut_short did not complete:\n%s", line)
			}
			if len(runs) >= cut && (outcome != "error" || !strings.HasSuffix(logField(line, "error"), "context canceled")) {
				t.Fatalf("a run at or after the cut must fail on the shutdown's error:\n%s", line)
			}
			runs = append(runs, table)
		case oldestMessage:
			oldestAfterRuns = len(runs) == len(past)
		case "dispatch: HNSW freeze inventory":
			inventoryAfterOldest = oldestAfterRuns
		}
	}
	if !slices.Equal(runs, past) {
		t.Fatalf("the cut-short pass logged run lines for %d relations, want one for each of the %d past the threshold, in its order; first difference at %d:\n%s",
			len(runs), len(past), firstDifference(runs, past), first)
	}
	if !oldestAfterRuns {
		t.Fatalf("the cut-short pass logged no oldest-relation line after its run lines:\n%s", first)
	}
	if !inventoryAfterOldest {
		t.Fatalf("the first pass read the catalog, was cut short and logged no inventory after its oldest-relation line:\n%s", first)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the cut-short pass's backend to end", func() (string, bool) {
		var left int
		if err := db.Pool.QueryRow(ctx, `select count(*) from pg_stat_activity
			where datname=current_database() and application_name=$1`, store.MaintenanceFreezeApplication).Scan(&left); err != nil {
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
	if got := strings.Count(output.String(), `msg="`+oldestMessage+`"`); got != 2 {
		t.Fatalf("want one oldest-relation line for each of the two passes, got %d:\n%s", got, output.String())
	}
}

// firstDifference is the first index at which a and b differ, or the shorter one's length.
func firstDifference(a, b []string) int {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}

// oldestMessage is the freeze's oldest-relation line as a reader of the log matches it.
const oldestMessage = "dispatch: freeze oldest relation"

// vacuumable is every relation the freeze may vacuum, as a login that owns its database sees it,
// with its age, the older of its own and its TOAST table's. It is written out here rather than
// read from FreezePopulation and Age, so a wrong population is not its own oracle.
const vacuumable = `select pg_catalog.format('%I.%I', n.nspname, c.relname) as name,
	greatest(age(c.relfrozenxid), coalesce(age(t.relfrozenxid), 0))::bigint as age,
	c.oid, n.nspname, c.relname
	from pg_class c join pg_namespace n on n.oid = c.relnamespace
	left join pg_class t on t.oid = c.reltoastrelid
	where c.relkind in ('r', 'm') and c.relpersistence <> 't' and not c.relisshared`

// logField reads one field of a text-handler line, or "" when it has none.
func logField(line, key string) string {
	value, _ := horizontest.Field(line, key)
	return value
}

// TestTheFreezeBackendCarriesTheMaintenanceIdentity: the freeze's VACUUM runs on a backend named
// dispatch-maintenance:freeze, which store.MaintenanceBackend matches, so a repair gate leaves it
// out. The VACUUM is held on a lock and found by its statement, on a table with an HNSW index that
// every build of the freeze vacuums, so a build that names its session otherwise still queues and
// fails on the name rather than the wait.
func TestTheFreezeBackendCarriesTheMaintenanceIdentity(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	for _, sql := range []string{
		`create table identity_slow (embedding vector(3)) with (autovacuum_enabled = false)`,
		`insert into identity_slow values ('[1,0,0]')`,
		`create index on identity_slow using hnsw (embedding vector_cosine_ops)`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `lock table identity_slow in share update exclusive mode`); err != nil {
		t.Fatal(err)
	}
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Threshold: 1, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	ended := make(chan struct{})
	go func() { w.Pass(ctx); close(ended) }()
	type backend struct {
		name        string
		maintenance bool
	}
	found := testwait.Until(t, "the freeze's VACUUM of identity_slow queued on the held lock, or the pass ending", func() (backend, bool) {
		select {
		case <-ended:
			t.Fatalf("the pass ended without queuing a VACUUM on identity_slow:\n%s", output.String())
		default:
		}
		var b backend
		err := db.Pool.QueryRow(ctx, `select a.application_name, (`+store.MaintenanceBackend+`)
			from pg_stat_activity a join pg_locks l on l.pid = a.pid
			where a.datname = current_database() and a.query like 'VACUUM %'
			and l.relation = 'identity_slow'::regclass and not l.granted`).Scan(&b.name, &b.maintenance)
		if errors.Is(err, pgx.ErrNoRows) {
			return b, false
		}
		if err != nil {
			t.Fatal(err)
		}
		return b, true
	})
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	<-ended
	if found.name != store.MaintenanceFreezeApplication || !found.maintenance {
		t.Errorf("the freeze's VACUUM ran as application_name %q (store.MaintenanceBackend matches: %t), want %q", found.name, found.maintenance, store.MaintenanceFreezeApplication)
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
	for _, sql := range []string{`create table timeout_heap (id int)`, `set lock_timeout='7s'`, `set statement_timeout='11s'`, `set transaction_timeout='13s'`} {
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
		var lock, statement, transaction string
		if err = conn.QueryRow(ctx, `select current_setting('lock_timeout'),current_setting('statement_timeout'),current_setting('transaction_timeout')`).Scan(&lock, &statement, &transaction); err != nil {
			t.Fatal(err)
		}
		if lock != "7s" || statement != "11s" || transaction != "13s" {
			t.Fatalf("after %s: lock=%s statement=%s transaction=%s", name, lock, statement, transaction)
		}
	}
}

// From PostgreSQL 17, transaction_timeout also bounds a single statement's implicit transaction,
// and when it fires it ends the session. A role or database default far shorter than a VACUUM
// would end every long freeze, so the VACUUM clears it for itself, as it clears statement_timeout.
// The database's new sessions take a 1 s transaction_timeout here, and the VACUUM of slow_lock
// waits on a lock for more than twice that before it runs, so it outlasts the limit by
// construction. The run must complete, and no run may fail.
func TestAVacuumOutlivesADatabaseTransactionTimeout(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	for _, sql := range []string{
		`create table slow_lock (embedding vector(3)) with (autovacuum_enabled=false)`,
		`insert into slow_lock values ('[1,0,0]')`,
		`create index on slow_lock using hnsw (embedding vector_cosine_ops)`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	// The lock holder's session predates the default and clears the limit for itself.
	holder, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(context.Background())
	var supported *string
	if err = holder.QueryRow(ctx, `select current_setting('transaction_timeout', true)`).Scan(&supported); err != nil {
		t.Fatal(err)
	}
	if supported == nil {
		t.Fatal("this server has no transaction_timeout; Dispatch requires PostgreSQL 17 or later")
	}
	name := db.Pool.Config().ConnConfig.Database
	if _, err = holder.Exec(ctx, `set transaction_timeout = 0`); err != nil {
		t.Fatal(err)
	}
	if _, err = holder.Exec(ctx, `alter database `+pgx.Identifier{name}.Sanitize()+` set transaction_timeout = '1s'`); err != nil {
		t.Fatal(err)
	}
	// Control: the freeze's login, a new session of this database, reads the default.
	probe, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	var inherited string
	err = probe.QueryRow(ctx, `select current_setting('transaction_timeout')`).Scan(&inherited)
	probe.Close(context.Background())
	if err != nil || inherited != "1s" {
		t.Fatalf("a new session's transaction_timeout is %q (%v), want the database's 1s", inherited, err)
	}
	if _, err = holder.Exec(ctx, `begin; lock table slow_lock in share update exclusive mode`); err != nil {
		t.Fatal(err)
	}
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Threshold: 1, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	ended := make(chan struct{})
	go func() { w.Pass(ctx); close(ended) }()
	testwait.Until(t, "the VACUUM of slow_lock waiting twice the transaction_timeout, or the pass ending", func() (string, bool) {
		select {
		case <-ended:
			return "the pass ended", true
		default:
		}
		var waited float64
		// Not the holder's session: inside its transaction pg_stat_activity is one cached snapshot.
		if err := db.Pool.QueryRow(ctx, `select coalesce(max(extract(epoch from clock_timestamp() - a.query_start)), 0)::float8
			from pg_stat_activity a join pg_locks l on l.pid = a.pid
			where a.datname = current_database() and a.application_name = $1
			and l.relation = 'slow_lock'::regclass and not l.granted`, store.MaintenanceFreezeApplication).Scan(&waited); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("the VACUUM has waited %.1f s", waited), waited >= 2
	})
	if _, err = holder.Exec(ctx, `commit`); err != nil {
		t.Fatal(err)
	}
	<-ended
	done := false
	for line := range strings.Lines(output.String()) {
		if msg, _ := horizontest.Field(line, "msg"); msg != "dispatch: HNSW freeze" {
			continue
		}
		outcome, _ := horizontest.Field(line, "outcome")
		if outcome != "done" {
			t.Fatalf("a run under the database's 1 s transaction_timeout did not complete:\n%s", output.String())
		}
		table, _ := horizontest.Field(line, "table")
		done = done || table == "public.slow_lock"
	}
	if !done {
		t.Fatalf("no completed run for public.slow_lock:\n%s", output.String())
	}
}

// The freeze reads only relations it can freeze: a table, a partition or a materialized view. A
// partitioned table's HNSW index is the parent of its partitions' indexes; the parent holds no rows
// and its relfrozenxid is 0, which age() reads as 2147483647, so a VACUUM of it every pass would
// freeze every partition and report no heap of its own. Another session's temporary table is that
// session's alone, and VACUUM skips it. Each partition and the materialized view are frozen and
// named in the inventory, each of them holding an HNSW index.
func TestTheFreezeReadsPartitionsAndViewsButNoPartitionedParentOrTemporaryTable(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	for _, sql := range []string{
		`create table freeze_parted (id int, embedding vector(3)) partition by list (id)`,
		`create table freeze_parted_a partition of freeze_parted for values in (1) with (autovacuum_enabled=false)`,
		`create table freeze_parted_b partition of freeze_parted for values in (2) with (autovacuum_enabled=false)`,
		`insert into freeze_parted values (1, '[1,0,0]'), (2, '[0,1,0]')`,
		`create index on freeze_parted using hnsw (embedding vector_cosine_ops)`,
		`create materialized view freeze_view as select id, embedding from freeze_parted_a`,
		`create index on freeze_view using hnsw (embedding vector_cosine_ops)`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	other, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close(context.Background())
	for _, sql := range []string{
		`create temporary table freeze_temp (embedding vector(3))`,
		`insert into freeze_temp values ('[1,0,0]')`,
		`create index on freeze_temp using hnsw (embedding vector_cosine_ops)`,
	} {
		if _, err = other.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	var temp string
	if err = other.QueryRow(ctx, `select format('%I.%I', n.nspname, c.relname) from pg_class c
		join pg_namespace n on n.oid = c.relnamespace where c.oid = 'freeze_temp'::regclass`).Scan(&temp); err != nil {
		t.Fatal(err)
	}
	// Control: the catalog holds an HNSW index on each excluded relation, and the parent's age is
	// past every threshold.
	var parentAge int64
	var excludedWithHNSW int
	if err = db.Pool.QueryRow(ctx, `select age(relfrozenxid)::bigint from pg_class where oid = 'freeze_parted'::regclass`).Scan(&parentAge); err != nil {
		t.Fatal(err)
	}
	if err = db.Pool.QueryRow(ctx, `select count(distinct i.indrelid) from pg_index i
		join pg_class idx on idx.oid = i.indexrelid join pg_am a on a.oid = idx.relam
		join pg_class c on c.oid = i.indrelid join pg_namespace n on n.oid = c.relnamespace
		where a.amname = 'hnsw' and format('%I.%I', n.nspname, c.relname) in ('public.freeze_parted', $1)`, temp).Scan(&excludedWithHNSW); err != nil {
		t.Fatal(err)
	}
	if parentAge != 2147483647 || excludedWithHNSW != 2 {
		t.Fatalf("the fixture must give the parent an age of 2147483647 (got %d) and both it and %s an HNSW index (got %d)", parentAge, temp, excludedWithHNSW)
	}
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Threshold: 1, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	w.Pass(ctx)
	outcomes := map[string]string{}
	var inventory []string
	for line := range strings.Lines(output.String()) {
		switch msg, _ := horizontest.Field(line, "msg"); msg {
		case "dispatch: HNSW freeze":
			table, _ := horizontest.Field(line, "table")
			outcomes[table], _ = horizontest.Field(line, "outcome")
		case "dispatch: HNSW freeze inventory":
			raw, _ := horizontest.Field(line, "tables")
			var listed []struct {
				Table string `json:"table"`
			}
			if err := json.Unmarshal([]byte(raw), &listed); err != nil {
				t.Fatal(err)
			}
			for _, entry := range listed {
				inventory = append(inventory, entry.Table)
			}
		}
	}
	// The exclusion first: a pass that reads an excluded relation also fails its run, and that
	// failure must not hide which relation it read.
	for _, excluded := range []string{"public.freeze_parted", temp} {
		if _, ran := outcomes[excluded]; ran || slices.Contains(inventory, excluded) {
			t.Fatalf("the pass read %s, which it cannot freeze; inventory %v:\n%s", excluded, inventory, output.String())
		}
	}
	for _, heap := range []string{"public.freeze_parted_a", "public.freeze_parted_b", "public.freeze_view"} {
		if outcomes[heap] != "done" || !slices.Contains(inventory, heap) {
			t.Fatalf("the pass did not freeze and inventory %s; inventory %v:\n%s", heap, inventory, output.String())
		}
	}
	for table, outcome := range outcomes {
		if outcome != "done" {
			t.Fatalf("the run for %s did not complete:\n%s", table, output.String())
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
	if err != nil || report.cutoff != 785 || report.cutoffAge != 1 || report.reported != "" || report.scans != 0 {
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
	// No relation qualifies at a threshold no age reaches. Since R5 the freeze judges every table,
	// the database's own catalogs among them, so the server's threshold (autovacuum_freeze_max_age
	// less Margin) would let a cluster old enough pass it: at 50,010,000 the threshold is 10,000, and
	// a cloned template's information_schema tables read 74,999 (builds run
	// 20261219T091723Z-353f8f57e3b0-f0b0).
	w := Worker{Pool: db.Pool, Threshold: math.MaxInt32, Logger: slog.New(slog.NewTextHandler(&output, nil))}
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
