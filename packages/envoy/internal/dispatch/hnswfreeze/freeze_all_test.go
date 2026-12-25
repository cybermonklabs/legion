package hnswfreeze

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
// the login may vacuum, not only the HNSW tables. One pass freezes a table with no HNSW index,
// a materialized view and pg_catalog.pg_type, each to the removable cutoff its run line names.
// Each is past the threshold before the pass (the first control), and pg_database, a shared
// catalog, is past it too (the second), and keeps its relfrozenxid and gets no line.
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
	// A relation's age counts the transaction IDs assigned since its relfrozenxid, which its
	// creation set from the transactions running then. The materialized view is made last, so where
	// no other session of the server takes an ID before the pass, its age is at most 1, the
	// threshold, and the pass rightly skips it. Two more IDs put each fixture past the threshold,
	// whatever the server's other sessions do.
	ageXIDs(t, ctx, db, 2)
	for _, name := range []string{"public.every_plain", "public.every_view", "pg_catalog.pg_type"} {
		var age int64
		if err := db.Pool.QueryRow(ctx, `select `+Age+` from pg_class c left join pg_class t on t.oid = c.reltoastrelid
			where c.oid = $1::regclass`, name).Scan(&age); err != nil {
			t.Fatal(err)
		}
		if age <= 1 {
			t.Fatalf("control: %s's age is %d, want past the threshold 1, so a pass that skips it fails", name, age)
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
// its TOAST table's. After the database is aged, the fixture freezes toast_past's heap alone,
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

// TestTheOldestRelationLineIsReadAfterThePassesLastVacuum: the oldest-relation line is read after
// the pass's last VACUUM. With a threshold of 1 the pass vacuums every relation; the database is
// aged first, so a line read before the vacuums gives an age no younger than the oldest age before
// the pass (the control). A relation's age grows with each transaction ID any session of the server
// takes, and the relation the pass vacuums first is its oldest at the end, so a line read after the
// vacuums is younger than that only where the server's other sessions took fewer IDs during the
// pass than the aging gave, and held no cutoff back. A pass after which pg_class's oldest age is
// below the oldest age before it is one where the control tells the two reads apart; until a pass
// shows that, the case ages the database again and runs another, and it reads the lines of that
// pass alone. The line comes after every run line and before the inventory; its reading time is not
// before the last run line's; and pg_class, read after the pass, holds the relation it names as the
// oldest, at no less than its logged age.
func TestTheOldestRelationLineIsReadAfterThePassesLastVacuum(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	var before int64
	var output *logtest.Buffer
	testwait.Until(t, "a pass after which pg_class's oldest age is below the oldest age before it", func() (string, bool) {
		ageXIDs(t, ctx, db, 20_000)
		if err := db.Pool.QueryRow(ctx, `select max(age) from (`+vacuumable+`) r`).Scan(&before); err != nil {
			t.Fatal(err)
		}
		output = &logtest.Buffer{}
		w := Worker{Pool: db.Pool, Threshold: 1, Logger: slog.New(slog.NewTextHandler(output, nil))}
		w.Pass(ctx)
		var after int64
		if err := db.Pool.QueryRow(ctx, `select max(age) from (`+vacuumable+`) r`).Scan(&after); err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("the oldest age was %d before the last pass and %d after it", before, after), after < before
	})
	var lastRun, oldest string
	for line := range strings.Lines(output.String()) {
		switch logField(line, "msg") {
		case "dispatch: HNSW freeze":
			if oldest != "" {
				t.Fatalf("a run line follows the oldest-relation line:\n%s", output.String())
			}
			lastRun = strings.TrimSuffix(line, "\n")
		case oldestMessage:
			if oldest != "" {
				t.Fatalf("one pass logged two oldest-relation lines:\n%s", output.String())
			}
			oldest = strings.TrimSuffix(line, "\n")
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

// TestTheInventoryStillNamesOnlyHNSWTables: the startup inventory names the HNSW tables alone
// while the pass reads every relation. A table with no HNSW index and pg_type each get a run line
// in the same first pass (the control: the pass read them), and the inventory names exactly the
// vacuumable relations that hold an HNSW index, each once.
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
