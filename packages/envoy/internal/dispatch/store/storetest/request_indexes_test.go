package storetest

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	wholeKeyControl  = "1 whole key: must pass"
	builtKeyControl  = "2 key built in the statement: must be LOST"
	fencedKeyControl = "3 key built first, offset 0: must pass"
	functionControl  = "16 the same table through a function of the owner: must pass"
)

func controlStatements(t *testing.T) map[string]string {
	t.Helper()
	read, err := indexControls()
	if err != nil {
		t.Fatal(err)
	}
	controls := map[string]string{}
	for _, control := range read {
		controls[control.at] = control.sql
	}
	for _, at := range []string{wholeKeyControl, builtKeyControl, fencedKeyControl} {
		if controls[at] == "" {
			t.Fatalf("the controls hold no statement %q", at)
		}
	}
	return controls
}

func controlArguments(sql string) []any {
	var arguments []any
	for number := 1; strings.Contains(sql, "$"+strconv.Itoa(number)); number++ {
		if strings.Contains(sql, "$"+strconv.Itoa(number)+"::text[]") {
			arguments = append(arguments, []string{"b1"})
		} else {
			arguments = append(arguments, "b1")
		}
	}
	return arguments
}

func sendControl(ctx context.Context, q store.Queryer, sql string) error {
	rows, err := q.Query(ctx, sql, controlArguments(sql)...)
	if err != nil {
		return err
	}
	rows.Close()
	return rows.Err()
}

func requestContext(ctx context.Context) context.Context {
	return store.WithViewer(ctx, store.Viewer{Open: true})
}

func requirePolicyOn(t *testing.T, q store.Queryer, table string) {
	t.Helper()
	var named bool
	if err := q.QueryRow(t.Context(), "select exists (select from pg_policy where polrelid = to_regclass($1))", "public."+table).Scan(&named); err != nil {
		t.Fatalf("read the policies of %s: %v", table, err)
	}
	if !named {
		t.Skipf("not applicable here: no policy on %s", table)
	}
}

func TestTheIndexCheckAnswersEachControlAsItIsNamed(t *testing.T) {
	t.Parallel()
	request := Request(t, Open(t))
	controls := controlStatements(t)
	ctx, sent := WithOwnRequestStatements(requestContext(t.Context()))
	for at, sql := range controls {
		if at == functionControl {
			continue
		}
		if err := sendControl(ctx, request.Pool, sql); err != nil {
			t.Fatalf("send the control %q: %v", at, err)
		}
	}

	report := sent.judge(t, nil)

	lost := map[string]struct{ table, column string }{
		"2": {"graph_tuples", "from_id"}, "4": {"issues", "search"}, "5": {"issues", "search"}, "6": {"issues", "key"},
		"10": {"issues", "search"}, "11": {"issues", "key"}, "13": {"issues", "key"},
	}
	answers := map[string]int{}
	for at, sql := range controls {
		if at == functionControl {
			continue
		}
		number, _, _ := strings.Cut(at, " ")
		_, answer, _ := strings.Cut(at, ": must be ")
		answers[answer]++
		if slices.ContainsFunc(report.notApplicable, func(line string) bool { return strings.Contains(line, strconv.Quote(at)) }) {
			continue
		}
		faults := slices.DeleteFunc(slices.Clone(report.faults), func(f IndexFault) bool { return f.SQL != sql })
		skipped := slices.ContainsFunc(report.skipped, func(s skippedStatements) bool { return s.first.sql == sql })
		if skipped != (answer == "SKIPPED") {
			t.Errorf("control %q: skipped is %t", at, skipped)
		}
		if answer == "CLOSED" {
			if len(faults) != 1 || !faults[0].Closed || faults[0].Table != "search_items" {
				t.Errorf("control %q: the check answered %v, want the use of a table of the server alone", at, faults)
			}
			continue
		}
		if answer != "LOST" {
			if len(faults) != 0 {
				t.Errorf("control %q: the check answered %v, want no fault", at, faults)
			}
			continue
		}
		want := lost[number]
		if !slices.ContainsFunc(faults, func(f IndexFault) bool {
			return f.Refused == nil && !f.Check && f.Table == want.table && slices.Contains(f.Without, want.column)
		}) {
			t.Errorf("control %q: the check answered %v, want the loss of %s.%s", at, faults, want.table, want.column)
		}
		for _, fault := range faults {
			if fault.Check || !strings.Contains(fault.Place, "storetest.sendControl (request_indexes_test.go:") {
				t.Errorf("control %q: the check answered %s, want only losses, at the function that sent the statement", at, fault)
			}
		}
	}
	if answers["LOST"] != 7 || answers["SKIPPED"] != 1 || answers["CLOSED"] != 1 || answers[""] != 6 || report.skips() != 1 {
		t.Errorf("the controls name the answers %v and the check skipped %d, want 7 LOST, 1 SKIPPED, 1 CLOSED and 6 that pass", answers, report.skips())
	}
}

func TestTheIndexCheckNamesALookupThatOnlyTheOwnerMakes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := Open(t)
	if _, err := database.Pool.Exec(ctx, `
		create table denied_probe (word text primary key);
		alter table denied_probe enable row level security;
		grant select on denied_probe to dispatch_app`); err != nil {
		t.Fatalf("make denied_probe: %v", err)
	}
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()

	report, err := checkStatements(ctx, connection.Conn(), []requestStatement{
		{sql: "select word from denied_probe where word = $1", place: "the denied read"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	if len(report.faults) != 1 || !report.faults[0].Check || report.faults[0].Table != "denied_probe" || report.faults[0].Whole ||
		len(report.faults[0].Without) != 0 || !slices.Equal(report.faults[0].Bitmaps, []string{"off", "on"}) {
		t.Errorf("the check answered %v, want one CHECK of denied_probe: with no policy the request's plan does not look into it", report.faults)
	}
}

func TestTheIndexCheckPairsLookupsOneToOne(t *testing.T) {
	t.Parallel()
	by := func(columns ...string) indexSearch { return indexSearch{columns: columns} }
	whole := indexSearch{whole: true}
	for _, tc := range []struct {
		name           string
		owner, request []indexSearch
		want           []IndexFault
	}{
		{"the same lookups in another order", []indexSearch{by("a"), by("a", "b")}, []indexSearch{by("a", "b"), by("a")}, nil},
		{"a wider lookup leaves the narrow one to the other", []indexSearch{by("a"), by("b")}, []indexSearch{by("a", "b"), by("a")}, nil},
		{"one lookup of two is weaker", []indexSearch{by("a"), by("a")}, []indexSearch{by("a"), by("p")}, []IndexFault{{Without: []string{"a"}}}},
		{"one lookup fewer", []indexSearch{by("a"), by("a")}, []indexSearch{by("a")}, []IndexFault{{Check: true}}},
		{"one lookup fewer beside a whole read of both", []indexSearch{by("a"), whole}, []indexSearch{whole}, []IndexFault{{Check: true}}},
		{"no lookup", []indexSearch{by("a")}, nil, []IndexFault{{Check: true}}},
		{"one weaker lookup for two", []indexSearch{by("c", "d"), by("a", "b")}, []indexSearch{by("a")}, []IndexFault{{Without: []string{"b"}}}},
		{"a whole read for a lookup", []indexSearch{by("a")}, []indexSearch{whole}, []IndexFault{{Without: []string{"a"}}, {Whole: true}}},
		{"a lookup that only the request makes", []indexSearch{by("a")}, []indexSearch{by("a"), by("p")}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var owner, request statementSearches
			for mode := range bitmapScans {
				owner.byTable[mode] = map[string][]indexSearch{"probe": tc.owner}
				request.byTable[mode] = map[string][]indexSearch{"probe": tc.request}
			}
			found := faultList{}

			comparePlans(requestStatement{sql: "select"}, owner, request, checkCatalog{protected: map[string]tableRows{"probe": {held: seededRows}}}, found, oneRowReads{})

			got := found.sorted()
			if len(got) != len(tc.want) {
				t.Fatalf("the check answered %v, want %d faults", got, len(tc.want))
			}
			for _, want := range tc.want {
				if !slices.ContainsFunc(got, func(f IndexFault) bool {
					return f.Table == "probe" && f.Refused == nil && f.Whole == want.Whole && f.Check == want.Check && slices.Equal(f.Without, want.Without)
				}) {
					t.Errorf("the check answered %v, want whole=%t check=%t without=%q", got, want.Whole, want.Check, want.Without)
				}
			}
		})
	}
}

func TestTheIndexCheckGivesAReasonForEachTextThatItSkips(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		sql   string
		names []string
	}{
		{"set local lock_timeout = '1s'", []string{"set"}},
		{"-- a comment; of its own line\nSET LOCAL lock_timeout = '1;s' -- and one at the end", []string{"set"}},
		{"savepoint kept; set local statement_timeout = 5;", []string{"savepoint", "set"}},
		{"/* only */ -- comments", []string{"no command"}},
		{"-- a comment\nselect 1 -- and one at the end", nil},
		{"set local statement_timeout = 5; select 1", nil},
		{"vacuum", nil},
	} {
		reason := whyNoPlan(tc.sql)
		if (reason != "") != (len(tc.names) != 0) || slices.ContainsFunc(tc.names, func(name string) bool { return !strings.Contains(reason, name) }) {
			t.Errorf("the reason to skip %q is %q, want one that names %q, or none", tc.sql, reason, tc.names)
		}
	}
}

func TestTheIndexCheckJudgesNoStatementOfTheOwner(t *testing.T) {
	t.Parallel()
	request := Request(t, Open(t))
	controls := controlStatements(t)
	ctx, sent := WithOwnRequestStatements(requestContext(t.Context()))
	const rule store.OwnerRule = "a rule of this test"
	tx, err := request.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := store.AsOwner(ctx, tx, rule, func(tx pgx.Tx) error { return sendControl(ctx, tx, controls[builtKeyControl]) }); err != nil {
		t.Fatalf("send a statement as the owner: %v", err)
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("", controls[wholeKeyControl], controlArguments(controls[wholeKeyControl])...)
		store.QueueAsOwner(b, rule, func(b *store.WriteBatch) {
			b.Queue("", controls[builtKeyControl], controlArguments(controls[builtKeyControl])...)
		})
		b.Queue("", controls[fencedKeyControl], controlArguments(controls[fencedKeyControl])...)
		return nil
	}); err != nil {
		t.Fatalf("send a batch with an owner section: %v", err)
	}

	faults := sent.LostIndexes(t)

	if len(faults) != 0 {
		t.Errorf("the check answered %v, want no fault: only the owner sent the statement that loses its key", faults)
	}
	judged := sent.Texts()
	want := []string{controls[wholeKeyControl], controls[fencedKeyControl]}
	slices.Sort(want)
	if !slices.Equal(judged, want) {
		t.Errorf("the check judged %q, want the two request members of the batch %q", judged, want)
	}
}

func TestTheIndexCheckNamesAStatementThatPostgresCannotPlan(t *testing.T) {
	t.Parallel()
	request := Request(t, Open(t))
	ctx, sent := WithOwnRequestStatements(requestContext(t.Context()))
	if _, err := request.Pool.Exec(ctx, "select 1 / 0"); err == nil {
		t.Fatal("Postgres divided by zero, so it can plan the statement")
	}

	faults := sent.LostIndexes(t)

	if len(faults) != 1 {
		t.Fatalf("the check answered %v, want one fault", faults)
	}
	var refused *pgconn.PgError
	if !errors.As(faults[0].Refused, &refused) || refused.Code != "22012" {
		t.Errorf("the check answered %s, want Postgres's division by zero (22012)", faults[0])
	}
	if !strings.Contains(faults[0].Place, "TestTheIndexCheckNamesAStatementThatPostgresCannotPlan (request_indexes_test.go:") {
		t.Errorf("the place is %q, want this test", faults[0].Place)
	}
}

func TestTheIndexCheckJudgesWholeReadsAndNeverPassesAnEmptyTable(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := Open(t)
	for _, table := range []struct{ name, index string }{
		{"whole_probe", "lower(word)"},
		{"empty_probe", "(word::integer)"},
	} {
		if _, err := database.Pool.Exec(ctx, `
			create table `+table.name+` (word text not null check (word <> 'x'), project_key text);
			create index on `+table.name+` (`+table.index+`);
			alter table `+table.name+` enable row level security;
			create policy viewer on `+table.name+` to dispatch_app using (project_key is null and (select dispatch_viewer_open()));
			grant select on `+table.name+` to dispatch_app`); err != nil {
			t.Fatalf("make %s: %v", table.name, err)
		}
	}
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Release()

	report, err := checkStatements(ctx, connection.Conn(), []requestStatement{
		{sql: "select word from whole_probe where lower(word) = $1", place: "the whole read"},
		{sql: "select word from empty_probe where word::integer = $1", place: "the empty read"},
		{sql: "savepoint kept; set local statement_timeout = '1s'", place: "the settings"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	named := func(is func(IndexFault) bool) bool { return slices.ContainsFunc(report.faults, is) }
	if !named(func(f IndexFault) bool {
		return f.Table == "whole_probe" && f.Whole && f.Place == "the whole read" && slices.Equal(f.Bitmaps, []string{"off", "on"})
	}) {
		t.Errorf("the check answered %v, want whole_probe read whole with and without bitmap scans", report.faults)
	}
	if !named(func(f IndexFault) bool { return f.Table == "whole_probe" && slices.Equal(f.Without, []string{"word"}) }) {
		t.Errorf("the check answered %v, want whole_probe searched without word", report.faults)
	}
	if !named(func(f IndexFault) bool {
		var refused *pgconn.PgError
		return f.Table == "empty_probe" && f.Place == "the empty read" && errors.As(f.Refused, &refused) && refused.Code == "22P02"
	}) {
		t.Errorf("the check answered %v, want empty_probe not proved, with why it holds no row", report.faults)
	}
	if len(report.faults) != 3 {
		t.Errorf("the check answered %d faults, want 3: %v", len(report.faults), report.faults)
	}
	if len(report.skipped) != 1 || report.skips() != 1 || report.skipped[0].first.place != "the settings" {
		t.Errorf("the check skipped %v, want only the settings", report.skipped)
	}
	var rows int
	if err := database.Pool.QueryRow(ctx, "select count(*) from whole_probe").Scan(&rows); err != nil || rows != 0 {
		t.Errorf("whole_probe holds %d rows after the check, %v, want its work rolled back", rows, err)
	}
}

const (
	ownerRunControls = `
		create function public.arch_good(q text) returns setof text language plpgsql stable security definer
			set search_path = pg_catalog, public, pg_temp as $$ begin
			return query select i.key from public.issues i where i.search @@ plainto_tsquery('english', q); end $$;
		create function public.arch_sql(q text) returns setof text language sql stable security definer
			set search_path = pg_catalog, public, pg_temp as $$
			select i.key from public.issues i where i.search @@ plainto_tsquery('english', q) $$;
		create function public.arch_bad(q text) returns setof text language plpgsql stable security definer
			set search_path = pg_catalog, public, pg_temp as $$ begin
			return query select i.key from public.issues i where to_tsvector('english', i.title) @@ plainto_tsquery('english', q); end $$;
		create function public.arch_dynamic(q text) returns setof text language plpgsql stable security definer
			set search_path = pg_catalog, public, pg_temp as $$ begin
			return query execute 'select i.key from public.issues i where i.search @@ plainto_tsquery(''english'', $1)' using q; end $$;
		create function public.arch_raises(q text) returns setof text language plpgsql stable security definer
			set search_path = pg_catalog, public, pg_temp as $$ begin raise exception 'no %', q; end $$;
		create function public."Arch_Mixed"(q text) returns setof text language plpgsql stable security definer
			set search_path = pg_catalog, public, pg_temp as $$ begin
			return query select i.key from public.issues i where to_tsvector('english', i.title) @@ plainto_tsquery('english', q); end $$;
		create function public.arch_nested(q text) returns setof text language plpgsql stable security definer
			set search_path = pg_catalog, public, pg_temp as $$ begin
			return query select mixed.key from public."Arch_Mixed"(q) mixed(key); end $$;
		create function public.arch_beside_one_row(q text) returns setof text language plpgsql stable security definer
			set search_path = pg_catalog, public, pg_temp as $$ begin
			return query select i.key from public.issues i where to_tsvector('english', i.title) @@ plainto_tsquery('english', q)
				and (select count(*) from public.embeddings_project_key_backfill) >= 0; end $$;
		grant execute on function public.arch_good(text), public.arch_sql(text), public.arch_bad(text), public.arch_dynamic(text),
			public.arch_raises(text), public."Arch_Mixed"(text), public.arch_nested(text), public.arch_beside_one_row(text) to dispatch_app`

	issuesToSearch = `
		insert into projects (key, name, default_assignee) values ('SWP', 's', 'a') on conflict do nothing;
		insert into issues (key, project_key, number, title, created_by, rank)
			select 'SWP-' || g, 'SWP', g, 'word' || g || ' common', jsonb_build_object('kind', 'user', 'id', 'a'), 'r' || lpad(g::text, 6, '0')
			from generate_series(1, 2000) g`

	searchedWord = "word7"
)

func requestStoreWithOwnerRunControls(t *testing.T) *store.Store {
	t.Helper()
	database := Open(t)
	if _, err := database.Pool.Exec(t.Context(), ownerRunControls); err != nil {
		t.Fatalf("make the functions: %v", err)
	}
	if err := learnOwnerRunFunctions(t.Context(), t.Name(), database.Pool); err != nil {
		t.Fatal(err)
	}
	return Request(t, database)
}

func sentOwnerRunControls(t *testing.T) *RequestStatements {
	t.Helper()
	request := requestStoreWithOwnerRunControls(t)
	ctx, sent := WithOwnRequestStatements(requestContext(t.Context()))
	for _, function := range []string{
		"arch_good", "arch_sql", "arch_bad", "arch_dynamic", "arch_raises", `public."Arch_Mixed"`, "arch_nested", "arch_beside_one_row",
	} {
		var found int
		err := request.Pool.QueryRow(ctx, "select count(*) from "+function+"($1)", searchedWord).Scan(&found)
		if (err != nil) != (function == "arch_raises") {
			t.Fatalf("call %s: %v", function, err)
		}
	}
	return sent
}

func faultsOf(faults []IndexFault, function string) []IndexFault {
	return slices.DeleteFunc(slices.Clone(faults), func(f IndexFault) bool { return f.Function != function })
}

func TestTheIndexCheckExecutesTheFunctionsThatRunAsTheirOwner(t *testing.T) {
	t.Parallel()
	sent := sentOwnerRunControls(t)

	report := sent.judge(t, []string{issuesToSearch, ownerRunControls})

	faults := report.faults
	for _, function := range []string{"arch_good", "arch_sql"} {
		if got := faultsOf(faults, function); len(got) != 0 {
			t.Errorf("the check answered %v, want no fault of %s, which searches issues by its index", got, function)
		}
	}
	for _, function := range []string{"arch_bad", "Arch_Mixed", "arch_nested", "arch_beside_one_row"} {
		if got := faultsOf(faults, function); len(got) != 1 || got[0].Table != "issues" || !got[0].Whole || got[0].Refused != nil {
			t.Errorf("the check answered %v, want %s to read issues whole, and no other fault of it", got, function)
		}
	}
	for _, function := range []string{"arch_dynamic", "arch_raises"} {
		if got := faultsOf(faults, function); len(got) != 1 || got[0].Table != "" || got[0].Refused == nil {
			t.Errorf("the check answered %v, want %s not proved", got, function)
		}
	}
	if len(faults) != 6 {
		t.Errorf("the check answered %d faults, want 6: %v", len(faults), faults)
	}
	if read := report.oneRow["embeddings_project_key_backfill"]; len(report.oneRow) != 1 || len(read.sent) != 1 {
		t.Errorf("the check names the reads of one row %q, want the one of arch_beside_one_row", report.oneRow.lines())
	}
	if shown := fmt.Sprintf("%v %#v", faults, faults); strings.Contains(shown, searchedWord) {
		t.Errorf("the faults hold the argument %q: %s", searchedWord, shown)
	}
}

func TestTheIndexCheckDoesNotPassAnOwnerRunSearchThatFindsNothing(t *testing.T) {
	t.Parallel()
	sent := sentOwnerRunControls(t)

	faults := sent.LostIndexes(t, ownerRunControls)

	if got := faultsOf(faults, "arch_good"); len(got) != 1 || got[0].Table != "issues" || got[0].Whole || got[0].Refused == nil {
		t.Errorf("the check answered %v, want arch_good not proved where its argument finds no row", got)
	}
}

func TestTheRecorderKeepsArgumentsOnlyForAFunctionThatRunsAsItsOwner(t *testing.T) {
	t.Parallel()
	request := requestStoreWithOwnerRunControls(t)
	ctx, sent := WithOwnRequestStatements(requestContext(t.Context()))
	const plain, calls = "select length($1::text)", `select count(*) from public."Arch_Mixed" /* a call */ ($1)`
	batch := &pgx.Batch{}
	batch.Queue(plain, searchedWord)
	batch.Queue(calls, searchedWord)
	if err := request.Pool.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatalf("send the batch: %v", err)
	}

	statements := sent.all()

	if len(statements) != 2 {
		t.Fatalf("the recorder holds %d statements, want 2", len(statements))
	}
	for _, statement := range statements {
		switch statement.sql {
		case calls:
			if !statement.kept || !slices.Equal(statement.args, []any{searchedWord}) {
				t.Errorf("the recorder kept %v of the call, want its argument", statement.args)
			}
		case plain:
			if statement.kept || statement.args != nil {
				t.Errorf("the recorder kept %v of a statement that calls no such function, want nothing", statement.args)
			}
		default:
			t.Errorf("the recorder holds %q, which this test did not send", statement.sql)
		}
	}
}

func TestAnIndexExceptionAdmitsOnlyTheReadThatItNames(t *testing.T) {
	t.Parallel()
	faults := []IndexFault{
		{Table: "small", Whole: true},
		{Table: "small", Refused: errors.New("no row")},
		{Table: "small", Closed: true, Place: "api.sender (file.go:1)"},
		{Table: "large", Whole: true},
		{Table: "large", Function: "reader", Refused: errors.New("too few rows")},
		{Refused: errors.New("no plan")},
	}

	kept, err := withoutExceptions(faults, []indexException{
		{table: "small", reason: "one row for each setting", sizeBound: "20 rows"},
		{table: "large", function: "reader", reason: "a test proves it with rows", sizeBound: "none"},
	})

	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 4 || kept[0].Refused == nil || !kept[1].Closed || kept[2].Table != "large" || kept[2].Function != "" || kept[3].Table != "" {
		t.Errorf("the exceptions left %v, want the empty small table, its closed use, the whole read of large and the statement with no plan", kept)
	}
	for _, exception := range []indexException{
		{table: "small", sizeBound: "20 rows"},
		{table: "small", reason: "one row for each setting"},
		{reason: "names nothing", sizeBound: "20 rows"},
	} {
		if _, err := withoutExceptions(faults, []indexException{exception}); err == nil {
			t.Errorf("the check took the exception %+v, want it refused", exception)
		}
	}
	for _, use := range []struct {
		sender string
		left   int
	}{{"api.sender", 5}, {"api.send", 6}} {
		if left, err := withoutClosedOnPurpose(faults, []closedUse{{table: "small", sender: use.sender, reason: "on purpose"}}); err != nil || len(left) != use.left {
			t.Errorf("the use of small by %s left %d faults, %v, want %d", use.sender, len(left), err, use.left)
		}
	}
	if _, err := withoutClosedOnPurpose(faults, []closedUse{{table: "small", sender: "api.sender"}}); err == nil {
		t.Error("the check took a closed use with no reason, want it refused")
	}
}

const (
	indexCheckChildEnv     = "STORETEST_INDEX_CHECK_CHILD"
	indexCheckChildTimeout = 5 * time.Minute
	silentRoute            = "GET /index-check/silent"
	sendingRoute           = "GET /index-check/sending"
)

func TestAProcessEndsWithOneWhereARequestLosesAnIndexAndEveryTestPasses(t *testing.T) {
	t.Parallel()
	requirePolicyOn(t, Open(t).Pool, "graph_tuples")
	for _, child := range []struct {
		control string
		exits   int
	}{
		{builtKeyControl, 1},
		{wholeKeyControl, 0},
	} {
		t.Run(child.control, func(t *testing.T) {
			t.Parallel()
			stdout, stderr, err := testwait.RunChild(t, os.Args[0], indexCheckChildTimeout, "^TestAProcessEndsWithOneWhereARequestLosesAnIndexChild$",
				indexCheckChildEnv+"="+child.control)
			exits := 0
			if exited := (*exec.ExitError)(nil); errors.As(err, &exited) {
				exits = exited.ExitCode()
			} else if err != nil {
				t.Fatalf("run the child: %v", err)
			}
			if !strings.Contains(stdout, "--- PASS: TestAProcessEndsWithOneWhereARequestLosesAnIndexChild (") {
				t.Fatalf("the child's test did not pass, so its exit code says nothing of the check:\n%s\nstderr:\n%s", stdout, stderr)
			}
			if exits != child.exits {
				t.Errorf("the child ended with %d, want %d:\n%s", exits, child.exits, stderr)
			}
			var named, silent string
			for line := range strings.Lines(stderr) {
				if strings.HasPrefix(line, "storetest: FAIL: ") {
					named += line
				}
				if strings.Contains(line, "mounted routes that sent no statement") {
					silent += line
				}
			}
			for _, want := range []string{"graph_tuples", "from_id", "storetest.sendControl (request_indexes_test.go:"} {
				if strings.Contains(named, want) != (child.exits == 1) {
					t.Errorf("the child named the faults %q, want %q there only where the key is lost", named, want)
				}
			}
			if !strings.Contains(silent, silentRoute) || strings.Contains(silent, sendingRoute) {
				t.Errorf("the child named the silent routes %q, want %q and not %q", silent, silentRoute, sendingRoute)
			}
		})
	}
}

func TestAProcessEndsWithOneWhereARequestLosesAnIndexChild(t *testing.T) {
	control := os.Getenv(indexCheckChildEnv)
	if control == "" {
		t.Skip(indexCheckChildEnv + " is not set: this test is the child of TestAProcessEndsWithOneWhereARequestLosesAnIndexAndEveryTestPasses")
	}
	request := Request(t, Open(t))
	store.NoteMountedRoute(silentRoute)
	store.NoteMountedRoute(sendingRoute)
	ctx := store.WithOwnerRules(requestContext(t.Context()), sendingRoute, nil)
	if err := sendControl(ctx, request.Pool, controlStatements(t)[control]); err != nil {
		t.Fatalf("send the control %q: %v", control, err)
	}
}
