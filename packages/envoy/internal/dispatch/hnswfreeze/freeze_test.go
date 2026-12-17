package hnswfreeze

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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
// R3's and R5's lines however it ends. The server's shutdown cancels the first pass while its VACUUM
// of cut_short waits for a lock. Every relation past the threshold still gets its run line, in the
// pass's order: each one the pass reached before cut_short completed, and cut_short, later_past and
// every relation after them fail on the ended context. The oldest-relation line follows the last
// run line and the inventory comes last. The next pass logs its own oldest-relation line and no
// second inventory.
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

// runLines is each relation's run lines in a freeze log, by its table field, in the log's order.
func runLines(raw string) map[string][]string {
	runs := map[string][]string{}
	for line := range strings.Lines(raw) {
		if logField(line, "msg") == "dispatch: HNSW freeze" {
			table := logField(line, "table")
			runs[table] = append(runs[table], strings.TrimSuffix(line, "\n"))
		}
	}
	return runs
}

// ageXIDs assigns count transaction IDs in one round trip, each to a subtransaction whose insert is
// rolled back, changing no server setting and no catalog.
func ageXIDs(t *testing.T, ctx context.Context, db *store.Store, count int) {
	t.Helper()
	for _, sql := range []string{
		`create table if not exists xid_fixture (id int) with (autovacuum_enabled = false)`,
		fmt.Sprintf(`do $$ begin for i in 1..%d loop begin insert into xid_fixture values (i); raise exception 'age fixture';
			exception when raise_exception then null; end; end loop; end $$`, count),
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("age the database: %v", err)
		}
	}
}

// TestAPassFreezesATableWithNoHNSWIndexAMaterializedViewAndPgType: the freeze covers every relation
// the login may vacuum, not only the HNSW tables (R5). One pass freezes a table with no HNSW index,
// a materialized view and pg_catalog.pg_type, each to the removable cutoff its run line names.
// pg_database, a shared catalog, is past the threshold too (the control), and keeps its
// relfrozenxid and gets no line.
func TestAPassFreezesATableWithNoHNSWIndexAMaterializedViewAndPgType(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	for _, sql := range []string{
		`create table every_plain (id int primary key, body text) with (autovacuum_enabled = false)`,
		`insert into every_plain select i, md5(i::text) from generate_series(1, 100) i`,
		`delete from every_plain where id % 2 = 0`,
		`create materialized view every_view as select id, body from every_plain`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	var sharedBefore string
	var sharedAge int64
	if err := db.Pool.QueryRow(ctx, `select relfrozenxid::text, age(relfrozenxid) from pg_class
		where oid = 'pg_catalog.pg_database'::regclass`).Scan(&sharedBefore, &sharedAge); err != nil {
		t.Fatal(err)
	}
	if sharedAge <= 1 {
		t.Fatalf("control: pg_database's age is %d, want past the threshold 1, so only its being shared keeps it out", sharedAge)
	}
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Threshold: 1, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	w.Pass(ctx)
	runs := runLines(output.String())
	for _, name := range []string{"public.every_plain", "public.every_view", "pg_catalog.pg_type"} {
		lines := runs[name]
		if len(lines) != 1 || logField(lines[0], "outcome") != "done" {
			t.Fatalf("the pass logged %v for %s, want one completed run:\n%s", lines, name, output.String())
		}
		var actual string
		if err := db.Pool.QueryRow(ctx, `select relfrozenxid::text from pg_class where oid = $1::regclass`, name).Scan(&actual); err != nil {
			t.Fatal(err)
		}
		if logField(lines[0], "cutoff") != actual || logField(lines[0], "relfrozenxid") != actual {
			t.Errorf("%s's catalog relfrozenxid %s is not the cutoff and relfrozenxid its run line names: %s", name, actual, lines[0])
		}
	}
	if lines := runs["pg_catalog.pg_database"]; len(lines) != 0 {
		t.Errorf("pg_database, a shared catalog, got a run line: %s", lines[0])
	}
	var sharedAfter string
	if err := db.Pool.QueryRow(ctx, `select relfrozenxid::text from pg_class where oid = 'pg_catalog.pg_database'::regclass`).Scan(&sharedAfter); err != nil {
		t.Fatal(err)
	}
	if sharedAfter != sharedBefore {
		t.Errorf("pg_database's relfrozenxid moved %s -> %s", sharedBefore, sharedAfter)
	}
}

// TestAPassFreezesATableWhoseToastIsPastTheThreshold: a relation's age is the older of its own and
// its TOAST table's (R5). After the database is aged, the fixture freezes toast_past's heap alone,
// so its own age is below the threshold while its TOAST table's is past it (the control: a pass
// judging the heap alone would skip it); a session that holds the removable cutoff back leaves the
// heap's age where it was, so the fixture freezes the heap again until it is below. The pass
// freezes the table, judged at its TOAST table's age, and the TOAST table's relfrozenxid moves below
// the threshold. The gap between the two ages is wide, so other tests taking transaction IDs
// between the fixture and the pass cannot close it.
func TestAPassFreezesATableWhoseToastIsPastTheThreshold(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	const threshold = 15_000
	for _, sql := range []string{
		`create table toast_past (body text) with (autovacuum_enabled = false, toast.autovacuum_enabled = false)`,
		`alter table toast_past alter column body set storage external`,
		`insert into toast_past select string_agg(md5(g::text), '') from generate_series(1, 400) g`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	ageXIDs(t, ctx, db, 2*threshold)
	toastAge := func() (string, int64, int64) {
		var frozen string
		var main, toast int64
		if err := db.Pool.QueryRow(ctx, `select t.relfrozenxid::text, age(c.relfrozenxid), age(t.relfrozenxid)
			from pg_class c join pg_class t on t.oid = c.reltoastrelid where c.oid = 'toast_past'::regclass`).Scan(&frozen, &main, &toast); err != nil {
			t.Fatal(err)
		}
		return frozen, main, toast
	}
	var toastBefore string
	var mainAge, toastAgeBefore int64
	testwait.Until(t, "toast_past's heap frozen below the threshold", func() (string, bool) {
		if _, err := db.Pool.Exec(ctx, `vacuum (freeze, process_toast false) toast_past`); err != nil {
			t.Fatalf("freeze toast_past's heap alone: %v", err)
		}
		toastBefore, mainAge, toastAgeBefore = toastAge()
		return fmt.Sprintf("heap age %d, TOAST age %d", mainAge, toastAgeBefore), mainAge < threshold
	})
	if toastAgeBefore <= threshold {
		t.Fatalf("the fixture must put toast_past's TOAST table past the threshold %d: heap %d, TOAST %d", threshold, mainAge, toastAgeBefore)
	}
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Threshold: threshold, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	w.Pass(ctx)
	lines := runLines(output.String())["public.toast_past"]
	if len(lines) != 1 || logField(lines[0], "outcome") != "done" {
		t.Fatalf("the pass logged %v for toast_past, whose TOAST table is past the threshold, want one completed run:\n%s", lines, output.String())
	}
	if judged, err := strconv.ParseInt(logField(lines[0], "age_before"), 10, 64); err != nil || judged < toastAgeBefore {
		t.Errorf("the run line judged toast_past at age %q, want its TOAST table's age, at least %d: %s", logField(lines[0], "age_before"), toastAgeBefore, lines[0])
	}
	toastAfter, _, toastAgeAfter := toastAge()
	if toastAfter == toastBefore || toastAgeAfter >= threshold {
		t.Errorf("toast_past's TOAST table kept relfrozenxid %s -> %s at age %d, want it frozen below the threshold %d", toastBefore, toastAfter, toastAgeAfter, threshold)
	}
}

// TestTheOldestRelationLineIsReadAfterThePassesLastVacuum: R5's oldest-relation line is read after
// the pass's last VACUUM. With a threshold of 1 the pass vacuums every relation, so the relation
// that was oldest before the pass is young after it; the database is aged first, so that relation
// was far older than any after the pass (the control: a line read before the vacuums fails here).
// The line comes after every run line and before the inventory; its reading time is not before the
// last run line's; and pg_class, read after the pass, holds the relation it names as the oldest, at
// no less than its logged age.
func TestTheOldestRelationLineIsReadAfterThePassesLastVacuum(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	ageXIDs(t, ctx, db, 20_000)
	var before int64
	if err := db.Pool.QueryRow(ctx, `select max(age) from (`+vacuumable+`) r`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Threshold: 1, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	w.Pass(ctx)
	var lastRun, oldest string
	for line := range strings.Lines(output.String()) {
		switch logField(line, "msg") {
		case "dispatch: HNSW freeze":
			if oldest != "" {
				t.Fatalf("a run line follows the oldest-relation line:\n%s", output.String())
			}
			lastRun = line
		case oldestMessage:
			if oldest != "" {
				t.Fatalf("one pass logged two oldest-relation lines:\n%s", output.String())
			}
			oldest = line
		case "dispatch: HNSW freeze inventory":
			if oldest == "" {
				t.Fatalf("the inventory came before the oldest-relation line:\n%s", output.String())
			}
		}
	}
	if lastRun == "" || oldest == "" {
		t.Fatalf("want run lines and then an oldest-relation line:\n%s", output.String())
	}
	relation := logField(oldest, "relation")
	logged, ageErr := strconv.ParseInt(logField(oldest, "age"), 10, 64)
	readAt, readErr := time.Parse(time.RFC3339, logField(oldest, "read_at"))
	ranAt, ranErr := time.Parse(time.RFC3339, logField(lastRun, "time"))
	if relation == "" || ageErr != nil || readErr != nil || ranErr != nil {
		t.Fatalf("read the oldest-relation line (%v, %v) and the last run line's time (%v): %s", ageErr, readErr, ranErr, oldest)
	}
	// The text handler floors both times to the millisecond, so a later read can print the same one.
	if readAt.Before(ranAt) {
		t.Errorf("the oldest relation was read at %s, before the pass's last run line at %s: %s", readAt, ranAt, oldest)
	}
	if logged >= before {
		t.Errorf("the line gives age %d, no younger than the oldest age before the pass, %d: it was read before the pass's vacuums: %s", logged, before, oldest)
	}
	var named *int64
	var oldestNow int64
	if err := db.Pool.QueryRow(ctx, `select (select age from (`+vacuumable+`) r where r.name = $1), (select max(age) from (`+vacuumable+`) r)`,
		relation).Scan(&named, &oldestNow); err != nil {
		t.Fatal(err)
	}
	if named == nil || *named < logged || *named != oldestNow {
		t.Errorf("after the pass, pg_class gives %s age %v and the oldest relation age %d, want %s the oldest at no less than its logged age %d", relation, named, oldestNow, relation, logged)
	}
}

// TestTheInventoryStillNamesOnlyHNSWTables: R3's startup line names the HNSW tables alone while
// R5's pass reads every relation. A table with no HNSW index and pg_type each get a run line in the
// same first pass (the control: the pass read them), and the inventory names exactly the vacuumable
// relations that hold an HNSW index, each once.
func TestTheInventoryStillNamesOnlyHNSWTables(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	for _, sql := range []string{
		`create table inventory_hnsw (embedding vector(3)) with (autovacuum_enabled = false)`,
		`insert into inventory_hnsw values ('[1,0,0]')`,
		`create index on inventory_hnsw using hnsw (embedding vector_cosine_ops)`,
		`create table inventory_plain (id int) with (autovacuum_enabled = false)`,
		`insert into inventory_plain values (1)`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	rows, err := db.Pool.Query(ctx, `select name from (`+vacuumable+`) r where exists (select from pg_index i
		join pg_class idx on idx.oid = i.indexrelid join pg_am a on a.oid = idx.relam
		where i.indrelid = r.oid and a.amname = 'hnsw') order by name`)
	if err != nil {
		t.Fatal(err)
	}
	want, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(want, "public.inventory_hnsw") || slices.Contains(want, "public.inventory_plain") {
		t.Fatalf("the fixture's HNSW tables are %v, want inventory_hnsw and no inventory_plain", want)
	}
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Threshold: 1, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	w.Pass(ctx)
	runs := runLines(output.String())
	for _, read := range []string{"public.inventory_plain", "pg_catalog.pg_type"} {
		if len(runs[read]) != 1 || logField(runs[read][0], "outcome") != "done" {
			t.Fatalf("control: the pass logged %v for %s, want one completed run:\n%s", runs[read], read, output.String())
		}
	}
	var listed []string
	for line := range strings.Lines(output.String()) {
		if logField(line, "msg") != "dispatch: HNSW freeze inventory" {
			continue
		}
		var entries []struct {
			Table string `json:"table"`
		}
		if err := json.Unmarshal([]byte(logField(line, "tables")), &entries); err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			listed = append(listed, entry.Table)
		}
	}
	slices.Sort(listed)
	if !slices.Equal(listed, want) {
		t.Errorf("the inventory names %v, want exactly the HNSW tables %v", listed, want)
	}
}

// oldestLinePattern is the oldest-relation line as the server's text handler writes it, with its
// level, its message and its three fields in order; a reader that matches it finds the line.
var oldestLinePattern = regexp.MustCompile(`^time=\S+ level=INFO msg="dispatch: freeze oldest relation" relation=(?:"[^"]*"|\S+) age=[0-9]+ read_at=\S+$`)

// TestTheOldestRelationLineKeepsItsMessage: the production acceptance and an operator read the
// freeze's oldest-relation line by its text, so the whole line is asserted as the literal a reader
// matches, through the text handler the server writes with: a reword, a lowered level or a renamed
// field fails here rather than silently stopping that reading.
func TestTheOldestRelationLineKeepsItsMessage(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	w.Pass(ctx)
	var lines []string
	for line := range strings.Lines(output.String()) {
		if strings.Contains(line, "dispatch: freeze oldest relation") {
			lines = append(lines, strings.TrimSuffix(line, "\n"))
		}
	}
	if len(lines) != 1 || !oldestLinePattern.MatchString(lines[0]) {
		t.Fatalf("want one line matching %s, got %q:\n%s", oldestLinePattern, lines, output.String())
	}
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

// cleanupFixture makes each named table in public, with one row and autovacuum off, and returns each
// one's relfrozenxid.
func cleanupFixture(t *testing.T, ctx context.Context, db *store.Store, names ...string) map[string]string {
	t.Helper()
	frozen := map[string]string{}
	for _, name := range names {
		for _, sql := range []string{
			`create table ` + name + ` (id int) with (autovacuum_enabled = false)`,
			`insert into ` + name + ` values (1)`,
		} {
			if _, err := db.Pool.Exec(ctx, sql); err != nil {
				t.Fatalf("%s: %v", sql, err)
			}
		}
		frozen[name] = relfrozenxid(t, ctx, db, name)
	}
	return frozen
}

func relfrozenxid(t *testing.T, ctx context.Context, db *store.Store, table string) string {
	t.Helper()
	var frozen string
	if err := db.Pool.QueryRow(ctx, `select relfrozenxid::text from pg_class where oid = $1::regclass`, table).Scan(&frozen); err != nil {
		t.Fatal(err)
	}
	return frozen
}

// recordCycleCleanup writes indexupkeep's row of the table: with a cycle cleanup started and its end
// not decided, or with no cleanup started, as a pass leaves the row once it has decided that end.
func recordCycleCleanup(t *testing.T, ctx context.Context, db *store.Store, table string, undecided bool) {
	t.Helper()
	if _, err := db.Pool.Exec(ctx, `insert into public.index_upkeep_tables (table_name, first_seen_option_off, cleanup_started_at)
		values ($1, false, case when $2 then clock_timestamp() end)`, table, undecided); err != nil {
		t.Fatalf("record %s's cycle cleanup: %v", table, err)
	}
}

// TestAPassLeavesATableWithAnUndecidedCycleCleanupBelowTheNearLimit: below the near-limit bound,
// 25,000,000 below autovacuum_freeze_max_age, the freeze leaves a table on which indexupkeep has
// started a cycle cleanup and not decided its end: its run line names skipped_cleanup_owed and its
// relfrozenxid stays. The controls: the table's age is below the server's own bound, and its
// neighbour past the threshold with no such cleanup is frozen in the same pass.
func TestAPassLeavesATableWithAnUndecidedCycleCleanupBelowTheNearLimit(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	before := cleanupFixture(t, ctx, db, "cleanup_owed", "cleanup_free")
	recordCycleCleanup(t, ctx, db, "public.cleanup_owed", true)
	var nearLimit, age int64
	if err := db.Pool.QueryRow(ctx, `select current_setting('autovacuum_freeze_max_age')::bigint - 25000000, age(relfrozenxid)
		from pg_class where oid = 'cleanup_owed'::regclass`).Scan(&nearLimit, &age); err != nil {
		t.Fatal(err)
	}
	if age >= nearLimit {
		t.Fatalf("control: cleanup_owed's age %d must be below the server's near-limit bound %d", age, nearLimit)
	}
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Threshold: 1, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	w.Pass(ctx)
	runs := runLines(output.String())
	if owed := runs["public.cleanup_owed"]; len(owed) != 1 || logField(owed[0], "outcome") != "skipped_cleanup_owed" {
		t.Errorf("the pass logged %v for cleanup_owed, whose cycle cleanup is undecided, want one run line with outcome skipped_cleanup_owed", owed)
	}
	if after := relfrozenxid(t, ctx, db, "cleanup_owed"); after != before["cleanup_owed"] {
		t.Errorf("cleanup_owed's relfrozenxid moved %s -> %s, though the freeze left it to its cleanup", before["cleanup_owed"], after)
	}
	if free := runs["public.cleanup_free"]; len(free) != 1 || logField(free[0], "outcome") != "done" {
		t.Errorf("control: the pass logged %v for cleanup_free, past the threshold with no cleanup, want one completed run", free)
	}
}

// TestATableAtTheNearLimitIsFrozenThoughItsCycleCleanupIsUndecided: from the near-limit bound on,
// wraparound comes first, and the freeze freezes a table whose cycle cleanup is undecided like any
// other. The control: the same worker with the bound above the table's age leaves it. Then, with the
// bound at the age the table had before the pass, which its age at the pass has reached, the pass
// freezes it to the cutoff its run line names.
func TestATableAtTheNearLimitIsFrozenThoughItsCycleCleanupIsUndecided(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	before := cleanupFixture(t, ctx, db, "cleanup_near")
	recordCycleCleanup(t, ctx, db, "public.cleanup_near", true)
	readAge := func() int64 {
		var age int64
		if err := db.Pool.QueryRow(ctx, `select age(relfrozenxid) from pg_class where oid = 'cleanup_near'::regclass`).Scan(&age); err != nil {
			t.Fatal(err)
		}
		return age
	}
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Threshold: 1, NearLimit: readAge() + 100_000_000, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	w.Pass(ctx)
	if near := runLines(output.String())["public.cleanup_near"]; len(near) != 1 || logField(near[0], "outcome") != "skipped_cleanup_owed" {
		t.Fatalf("control: with the bound above its age the pass logged %v for cleanup_near, want skipped_cleanup_owed", near)
	}
	if after := relfrozenxid(t, ctx, db, "cleanup_near"); after != before["cleanup_near"] {
		t.Fatalf("control: cleanup_near's relfrozenxid moved %s -> %s below the bound", before["cleanup_near"], after)
	}
	w.NearLimit = readAge()
	mark := len(output.String())
	w.Pass(ctx)
	near := runLines(output.String()[mark:])["public.cleanup_near"]
	if len(near) != 1 || logField(near[0], "outcome") != "done" {
		t.Fatalf("at the near-limit bound %d the pass logged %v for cleanup_near, want one completed run", w.NearLimit, near)
	}
	if after := relfrozenxid(t, ctx, db, "cleanup_near"); logField(near[0], "cutoff") != after {
		t.Errorf("cleanup_near's relfrozenxid %s is not the cutoff its run line names: %s", after, near[0])
	}
}

// TestATableWhoseCycleCleanupIsDecidedIsFrozen: a table whose row in indexupkeep's record holds no
// started cleanup, as a pass leaves it once it has decided that cleanup's end, is frozen. The
// control: in the same pass, a table whose cleanup is undecided is left, so the skip is live here.
func TestATableWhoseCycleCleanupIsDecidedIsFrozen(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	before := cleanupFixture(t, ctx, db, "cleanup_decided", "cleanup_undecided")
	recordCycleCleanup(t, ctx, db, "public.cleanup_decided", false)
	recordCycleCleanup(t, ctx, db, "public.cleanup_undecided", true)
	var output logtest.Buffer
	w := Worker{Pool: db.Pool, Threshold: 1, Logger: slog.New(slog.NewTextHandler(&output, nil))}
	w.Pass(ctx)
	runs := runLines(output.String())
	if undecided := runs["public.cleanup_undecided"]; len(undecided) != 1 || logField(undecided[0], "outcome") != "skipped_cleanup_owed" {
		t.Fatalf("control: the pass logged %v for cleanup_undecided, want skipped_cleanup_owed", undecided)
	}
	decided := runs["public.cleanup_decided"]
	if len(decided) != 1 || logField(decided[0], "outcome") != "done" {
		t.Fatalf("the pass logged %v for cleanup_decided, whose cleanup's end is decided, want one completed run", decided)
	}
	if after := relfrozenxid(t, ctx, db, "cleanup_decided"); after == before["cleanup_decided"] || logField(decided[0], "cutoff") != after {
		t.Errorf("cleanup_decided's relfrozenxid went %s -> %s, want the cutoff its run line names: %s", before["cleanup_decided"], after, decided[0])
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
