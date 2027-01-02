//go:build testhooks

package storetest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	wholeKeyControl  = "1 whole key: must pass"
	builtKeyControl  = "2 key built in the statement: must be LOST"
	fencedKeyControl = "3 key built first, offset 0: must pass"
	lostIssueControl = "6 coalesce: must be LOST"
	keptIssueControl = "9 plain key: must pass"
	closedControl    = "15 a direct read of a table of the server: must be CLOSED"
	functionControl  = "16 the same table through a function of the owner: must pass"
)

func checkStatements(ctx context.Context, conn *pgx.Conn, statements []requestStatement, rows []string) (indexReport, error) {
	return checkStatementsWithProofs(ctx, conn, statements, rows, nil)
}

func checkStatementsWithProofs(ctx context.Context, conn *pgx.Conn, statements []requestStatement, rows []string, proofs map[string]OwnerFunctionProof) (indexReport, error) {
	asked, err := askDatabase(ctx, conn, statements, rows)
	if err != nil {
		return indexReport{}, err
	}
	return asked.judge(statements, proofs), nil
}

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
	for _, at := range []string{wholeKeyControl, builtKeyControl, fencedKeyControl, lostIssueControl, keptIssueControl, closedControl} {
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

func sendControlFromServer(ctx context.Context, q store.Queryer, sql string) error {
	return store.SendRequestStatementForTest(ctx, q, sql, controlArguments(sql)...)
}

func allowClosedPrivilegeError(err error) error {
	if store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		return nil
	}
	return err
}

type forwardingQueryer struct{ store.Queryer }

func (f forwardingQueryer) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	return f.Queryer.Query(ctx, sql, args...)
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

func requireJudgedProcesses(t *testing.T, q store.Queryer) {
	t.Helper()
	if server, loses := ServerLosesLeakyIndexConditions(t, q); !loses {
		t.Skipf("not applicable here: the check at the end of a process judges nothing on PostgreSQL %s, which is older than 18.7", server)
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
		err := sendControl(ctx, request.Pool, sql)
		if at == closedControl {
			err = allowClosedPrivilegeError(err)
		}
		if err != nil {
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
			if len(faults) != 1 || !faults[0].Closed || faults[0].Table != closedControlTable {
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

func TestTheIndexCheckAnswersTheSameOnSeveralDatabasesAsOnOne(t *testing.T) {
	t.Parallel()
	ready(t)
	ctx := testwait.Context(t)
	end, bounded := testdb.ConnectEnd(t)
	controls, err := indexControls()
	if err != nil {
		t.Fatal(err)
	}
	var statements []requestStatement
	for index, control := range controls {
		statements = append(statements, requestStatement{sql: control.sql, place: fmt.Sprintf("control %d", index)})
	}
	statements = append(statements,
		requestStatement{sql: "select public.dispatch_session_visible($1)", place: "a function that runs as its owner", args: []any{"no-such-session"}, kept: true},
		requestStatement{sql: "select nothing from no_such_table", place: "no plan"},
	)
	judged := func(clones int) (texts []string) {
		t.Helper()
		report, err := judgeRequestStatements(ctx, statements, nil, end, bounded, ownerFunctionProofs, clones)
		if err != nil {
			t.Fatalf("judge on %d databases: %v", clones, err)
		}
		for _, fault := range report.faults {
			texts = append(texts, fault.String())
		}
		for _, deferred := range report.deferred {
			texts = append(texts, fmt.Sprint(deferred.function, deferred.table, deferred.reason, len(deferred.sent)))
		}
		for _, skipped := range report.skipped {
			texts = append(texts, skipped.String())
		}
		return append(append(texts, report.oneRow.lines()...), report.unseen...)
	}

	one := judged(1)
	if lost := slices.DeleteFunc(slices.Clone(one), func(text string) bool { return !strings.Contains(text, "lost index: issues is searched without key") }); len(lost) == 0 {
		t.Fatalf("one database answered %q, want the lost lookups of issues among them, which the comparison needs", one)
	}
	if several := judged(3); !slices.Equal(several, one) {
		t.Errorf("three databases answered\n%s\nwant the answer of one\n%s", strings.Join(several, "\n"), strings.Join(one, "\n"))
	}
	if _, err := judgeRequestStatements(ctx, statements, []string{"insert into no_such_table values (1)"}, end, bounded, nil, 3); err == nil || !strings.Contains(err.Error(), "store the test's rows") {
		t.Errorf("three databases that cannot take the test's rows answered %v, want that reason", err)
	}
}

func TestTheIndexCheckFindsACallInEverySpellingOfItsName(t *testing.T) {
	t.Parallel()
	catalog := checkCatalog{bodies: map[string]catalogBody{"probe_name": {Name: "probe_name"}, "probe_view": {Name: "probe_view", View: true}}}
	for _, tc := range []struct {
		sql  string
		want []string
	}{
		{"select probe_name(1)", []string{"probe_name"}},
		{"select PUBLIC.Probe_Name(1) from probe_view", []string{"probe_name"}},
		{`select public."probe_name"(1)`, []string{"probe_name"}},
		{`select U&"probe\005fname"(1)`, []string{"probe_name"}},
		{"select probe_names, 'probe_name' from probe_view", nil},
		{"select probe_names from probe_view", nil},
	} {
		if got, err := catalog.calledIn(tc.sql); err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s calls %q, %v, want %q", tc.sql, got, err, tc.want)
		}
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

func TestTheIndexCheckNamesEachLookupThatTheRequestLoses(t *testing.T) {
	t.Parallel()
	lookup := func(alias, condition string) planNode {
		return planNode{Type: "Index Scan", Relation: "probe", Alias: alias, Index: "probe_pkey", IndexCond: condition}
	}
	plans := map[string]planNode{
		"owner": {Type: "Nested Loop", Plans: []planNode{
			lookup("p", "(p.id = k.id)"), lookup("p_1", "(p_1.id = (InitPlan 3).col1)"), lookup("p_2", "(p_2.id = (InitPlan 7).col1)"),
		}},
		"request": {Type: "Nested Loop", Plans: []planNode{
			lookup("p_1", "(p_1.id = (InitPlan 12).col1)"), lookup("p", "(p.id = k.id)"), {Type: "Seq Scan", Relation: "probe", Alias: "p_2"},
		}},
	}
	var owner, request statementSearches
	for mode := range bitmapScans {
		owner.byTable[mode], request.byTable[mode] = map[string][]indexSearch{}, map[string][]indexSearch{}
		plans["owner"].search("", "", nil, owner.byTable[mode])
		plans["request"].search("", "", nil, request.byTable[mode])
	}
	found := faultList{}

	comparePlans(requestStatement{sql: "select"}, owner, request, checkCatalog{protected: map[string]tableRows{"probe": {held: seededRows}}}, found, oneRowReads{})

	got := found.sorted()
	if len(got) == 0 {
		t.Fatal("the check answered no fault for a lookup that only the owner makes")
	}
	for _, fault := range got {
		if !slices.Equal(fault.Lookups, []string{"(p.id = (InitPlan).col1)"}) {
			t.Errorf("the check answered %v, want the one lookup of the owner's that the request does not make, as (p.id = (InitPlan).col1)", fault)
		}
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
		{"fetch forward 500 from listed", []string{"fetch"}},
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

func TestTheIndexCheckJudgesACursorWhereItIsDeclared(t *testing.T) {
	t.Parallel()
	ctx, conn := checkConnection(t)

	report, err := checkStatements(ctx, conn, []requestStatement{
		{sql: "declare listed no scroll cursor for select i.key from unnest($1::text[], $2::text[]) p(a, b) join issues i on i.key = coalesce(p.a, p.b)", place: "the declaration"},
		{sql: "fetch forward 500 from listed", place: "the fetch"},
	}, nil)
	if err != nil {
		t.Fatal(err)
	}

	if !slices.ContainsFunc(report.faults, func(f IndexFault) bool {
		return f.Table == "issues" && slices.Equal(f.Without, []string{"key"})
	}) || slices.ContainsFunc(report.faults, func(f IndexFault) bool { return f.Place != "the declaration" }) {
		t.Errorf("the check answered %v, want the loss of issues.key at the declaration alone", report.faults)
	}
	if len(report.skipped) != 1 || report.skipped[0].first.place != "the fetch" {
		t.Errorf("the check skipped %v, want the fetch alone", report.skipped)
	}
}

func TestTheIndexCheckJudgesNoStatementOfTheOwner(t *testing.T) {
	t.Parallel()
	request := Request(t, Open(t))
	controls := controlStatements(t)
	ctx, sent := WithOwnRequestStatements(requestContext(t.Context()))
	const rule ownerrule.Rule = "a rule of this test"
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
	if !store.ReadSQLState(faults[0].Refused).Is(pgerrcode.DivisionByZero) {
		t.Errorf("the check answered %s, want Postgres's division by zero (%s)", faults[0], pgerrcode.DivisionByZero)
	}
	if !strings.Contains(faults[0].Place, "TestTheIndexCheckNamesAStatementThatPostgresCannotPlan (request_indexes_test.go:") {
		t.Errorf("the place is %q, want this test", faults[0].Place)
	}
}

type pauseBeforeScanCounters struct {
	once  sync.Once
	pause func()
}

func (p *pauseBeforeScanCounters) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "pg_stat_get_xact_numscans") {
		p.once.Do(p.pause)
	}
	return ctx
}

func (*pauseBeforeScanCounters) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestTheIndexCheckOutwaitsItsOwnWorkBetweenTwoStatements(t *testing.T) {
	t.Parallel()
	const (
		sessionLimit = 400 * time.Millisecond
		function     = "dispatch_session_visible"
	)
	for _, check := range []struct {
		name string
		run  func(ctx context.Context, conn *pgx.Conn) error
	}{
		{"of the statements", func(ctx context.Context, conn *pgx.Conn) error {
			_, err := checkStatements(ctx, conn, []requestStatement{
				{sql: "select public." + function + "($1)", place: "the call", args: []any{"no-such-session"}, kept: true},
			}, nil)
			return err
		}},
		{"of the owner-run functions", func(ctx context.Context, conn *pgx.Conn) error {
			_, err := proveOwnerFunctions(ctx, conn, map[string]OwnerFunctionProof{function: ownerFunctionProofs[function]})
			return err
		}},
	} {
		t.Run(check.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			paused := false
			pool := Traced(t, Open(t).Pool, &pauseBeforeScanCounters{pause: func() {
				paused = true
				testwait.Span(t, 3*sessionLimit, "the check's transaction sits idle while the check works in Go")
			}}, map[string]string{"idle_in_transaction_session_timeout": strconv.FormatInt(sessionLimit.Milliseconds(), 10)})
			connection, err := pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer connection.Release()

			if err := check.run(ctx, connection.Conn()); err != nil {
				t.Errorf("the check paused for %s on a session that may sit idle for %s: %v", 3*sessionLimit, sessionLimit, err)
			}
			if !paused {
				t.Error("the check read no scan counters, so it did not pause")
			}
		})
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
		return f.Table == "empty_probe" && f.Place == "the empty read" && store.ReadSQLState(f.Refused).Is(pgerrcode.InvalidTextRepresentation)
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
				and (select count(*) from public.key_fill_control) >= 0; end $$;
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

func ownerFaultsOf(faults []OwnerFunctionFault, function string) []OwnerFunctionFault {
	return slices.DeleteFunc(slices.Clone(faults), func(f OwnerFunctionFault) bool { return f.Function != function })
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
	if read := report.oneRow["key_fill_control"]; len(report.oneRow) != 1 || len(read.sent) != 1 {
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

func TestTheTransportSessionOwnerFunctionsPassTheirCatalogueProofs(t *testing.T) {
	t.Parallel()
	ctx, conn := checkConnection(t)

	faults, err := proveOwnerFunctions(ctx, conn, ownerFunctionProofs)
	if err != nil {
		t.Fatal(err)
	}

	for _, fn := range []string{"dispatch_session_visible", "dispatch_session_content_visible", "session_title_readable"} {
		if got := ownerFaultsOf(faults, fn); len(got) != 0 {
			t.Errorf("transport session function %s failed its catalogue proof: %v", fn, got)
		}
	}
}

func TestAnIndexEntryOfARolledBackRowProvesNothing(t *testing.T) {
	t.Parallel()
	ctx, conn := checkConnection(t)
	listed := ownerFunctionProofs["dispatch_session_visible"]
	unseeded := OwnerFunctionProof{Calls: ownerFunctionProofs["dispatch_session_content_visible"].Calls}
	faults, err := proveOwnerFunctions(ctx, conn, map[string]OwnerFunctionProof{
		"dispatch_session_visible": listed, "dispatch_session_content_visible": unseeded,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := ownerFaultsOf(faults, "dispatch_session_visible"); len(got) != 0 {
		t.Fatalf("the seeded proof failed: %v", got)
	}
	if got := ownerFaultsOf(faults, "dispatch_session_content_visible"); !slices.ContainsFunc(got, func(fault OwnerFunctionFault) bool { return fault.Table == "agent_sessions" && fault.Refused != nil }) {
		t.Errorf("a call that finds only the rolled-back row of an earlier proof answers %v, want agent_sessions not proved", got)
	}
}

func TestTheOwnerFunctionCatalogueFailsAnIdTextWholeLookup(t *testing.T) {
	t.Parallel()
	const handoffID = "11111111-1111-4111-8111-111111111111"
	ctx, conn := checkConnection(t, `
		create function public.probe_id_text_lookup(wanted text) returns setof uuid
		language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
			select h.id from public.handoffs h where h.id::text = wanted
		$$;
		grant execute on function public.probe_id_text_lookup(text) to dispatch_app`)
	proofs := maps.Clone(ownerFunctionProofs)
	proofs["probe_id_text_lookup"] = OwnerFunctionProof{
		Rows: []string{
			`insert into public.projects (key, name, default_assignee) values ('CAT', 'catalogue', 'a') on conflict do nothing`,
			`insert into public.issues (key, project_key, number, title, created_by, rank) values ('CAT-1', 'CAT', 1, 'handoff host', '{"kind":"user","id":"a"}'::jsonb, 'r000001') on conflict do nothing`,
			`insert into public.handoffs (id, issue_key, phase, version, body, author) values ('` + handoffID + `'::uuid, 'CAT-1', 'plan', 1, 'notes', '{"kind":"user","id":"a"}'::jsonb) on conflict do nothing`,
		},
		Calls: []OwnerFunctionCall{
			{SQL: `select * from public.probe_id_text_lookup($1)`, Args: []any{handoffID}},
		},
	}

	faults, err := proveOwnerFunctions(ctx, conn, proofs)
	if err != nil {
		t.Fatal(err)
	}

	got := ownerFaultsOf(faults, "probe_id_text_lookup")
	whole := func(f OwnerFunctionFault) bool { return f.Table == "handoffs" && f.Whole }
	if !slices.ContainsFunc(got, whole) {
		t.Errorf("id::text whole lookup answered %v, want whole-read fault on handoffs", got)
	}
	for _, exception := range []struct {
		table, function string
		admits          bool
	}{
		{"handoffs", "probe_id_text_lookup", true},
		{"handoffs", "dispatch_session_visible", false},
		{"issues", "probe_id_text_lookup", false},
		{"handoffs", "", false},
	} {
		left, err := withoutExceptedReads(got, []indexException{
			{table: exception.table, function: exception.function, reason: "on purpose", sizeBound: "1,001 rows"},
		})
		if err != nil || slices.ContainsFunc(left, whole) == exception.admits {
			t.Errorf("an exception of %q in %q left %v, %v, want the whole read admitted: %t", exception.table, exception.function, left, err, exception.admits)
		}
	}
}

func TestTheOwnerFunctionCatalogueFailsAListedCallThatFindsNoRow(t *testing.T) {
	t.Parallel()
	ctx, conn := checkConnection(t, `
		create function public.probe_indexed_issue(wanted text) returns setof text
		language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
			select i.key from public.issues i where i.key = wanted
		$$;
		grant execute on function public.probe_indexed_issue(text) to dispatch_app`)
	proofs := maps.Clone(ownerFunctionProofs)
	proofs["probe_indexed_issue"] = OwnerFunctionProof{
		Calls: []OwnerFunctionCall{
			{SQL: `select * from public.probe_indexed_issue($1)`, Args: []any{"NO-SUCH-ISSUE"}},
		},
	}

	faults, err := proveOwnerFunctions(ctx, conn, proofs)
	if err != nil {
		t.Fatal(err)
	}

	got := ownerFaultsOf(faults, "probe_indexed_issue")
	if !slices.ContainsFunc(got, func(f OwnerFunctionFault) bool {
		return f.Refused != nil && strings.Contains(f.Refused.Error(), "found no row")
	}) {
		t.Errorf("listed call finding no row answered %v, want found-no-row fault", got)
	}
}

func TestTheOwnerFunctionCatalogueFailsACallThatReadsATableItCallsUnread(t *testing.T) {
	t.Parallel()
	const probe = "probe_reads_an_issue"
	ctx, conn := checkConnection(t, `
		create function public.probe_reads_an_issue(wanted text) returns setof text
		language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
			select i.key from public.issues i where i.key = wanted
		$$;
		grant execute on function public.probe_reads_an_issue(text) to dispatch_app`)

	faults, err := proveOwnerFunctions(ctx, conn, map[string]OwnerFunctionProof{probe: {
		Rows:   []string{catalogueProject, catalogueIssues},
		Calls:  ownerCalls(`select * from public.probe_reads_an_issue('CAT-1')`),
		Unread: map[string]string{"issues": "a wrong reason"},
	}})
	if err != nil {
		t.Fatal(err)
	}

	if got := ownerFaultsOf(faults, probe); len(got) != 1 || got[0].Table != "issues" || got[0].Refused == nil || !strings.Contains(got[0].Refused.Error(), "a wrong reason") {
		t.Errorf("%s answered %v, want one fault that names issues and the wrong reason", probe, got)
	}
}

func TestTheOwnerFunctionCatalogueRunsTheSetupOfOneCallForThatCallAlone(t *testing.T) {
	t.Parallel()
	const probe = "probe_issue_of_one_call"
	ctx, conn := checkConnection(t, `
		create function public.probe_issue_of_one_call(wanted text) returns setof text
		language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
			select i.key from public.issues i where i.key = wanted
		$$;
		grant execute on function public.probe_issue_of_one_call(text) to dispatch_app`)
	const call = `select * from public.probe_issue_of_one_call('CAT-1')`

	faults, err := proveOwnerFunctions(ctx, conn, map[string]OwnerFunctionProof{
		probe: {Calls: []OwnerFunctionCall{{Setup: []string{catalogueIssues}, SQL: call}, {SQL: call}}},
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := ownerFaultsOf(faults, probe); len(got) != 1 || got[0].Table != "" || got[0].Refused == nil || !strings.Contains(got[0].Refused.Error(), "found no row") {
		t.Errorf("%s answered %v, want only the call without the setup to find no row", probe, got)
	}
}

func TestASQLBodyReachesNoTableThatOnlyItsParameterNames(t *testing.T) {
	t.Parallel()
	ctx, conn := checkConnection(t, `
		create function public.probe_takes_a_name(issues text[]) returns boolean
		language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
			select 'word' = any(issues)
		$$;
		create function public.probe_reads_a_relation(issues text[]) returns bigint
		language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
			select count(*) from asks a where a.issue_key = any(issues)
		$$;
		create function public.probe_reads_through(wanted text) returns boolean
		language sql stable security definer set search_path = pg_catalog, public, pg_temp
		begin atomic
			select public.probe_reads_a_relation(array[i.key]) > 0 from public.issues i where i.key = wanted;
		end`)
	_, catalog := prepared(t, ctx, conn)

	for function, want := range map[string][]string{
		"probe_takes_a_name":     nil,
		"probe_reads_a_relation": {"asks"},
		"probe_reads_through":    {"asks", "issues"},
	} {
		if tables, dynamic := catalog.reachedFrom(function); !slices.Equal(tables, want) || dynamic {
			t.Errorf("%s reaches %q, dynamic %t, want %q and no built SQL", function, tables, dynamic, want)
		}
	}
}

func TestAFunctionIsNotJudgedByWhatTheViewerFunctionsRead(t *testing.T) {
	t.Parallel()
	ctx, conn := checkConnection(t, `
		create function public.probe_asks_the_viewer(wanted text) returns setof text
		language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
			select i.key from public.issues i where i.key = wanted and i.project_key = any((select public.dispatch_viewer_projects())::text[])
		$$;
		create function public.probe_reads_projects_too(wanted text) returns setof text
		language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
			select p.key from public.projects p where p.key = wanted and p.key = any((select public.dispatch_viewer_projects())::text[])
		$$`)
	_, catalog := prepared(t, ctx, conn)

	for function, want := range map[string][]string{
		"probe_asks_the_viewer":    {"issues"},
		"probe_reads_projects_too": {"projects"},
		"dispatch_viewer_projects": {"projects"},
		"dispatch_privacy_active":  {"project_privacy_preparations", "projects"},
	} {
		if tables, dynamic := catalog.reachedFrom(function); !slices.Equal(tables, want) || dynamic {
			t.Errorf("%s reaches %q, dynamic %t, want %q and no built SQL", function, tables, dynamic, want)
		}
	}
}

// TestTheCatalogueTellsAFunctionsOwnReadOfProjectsFromTheViewers: dispatch_viewer_projects reads every project, and a
// function that asks for the list may read projects itself. One that finds its project by key passes, and one that reads each
// project does not.
func TestTheCatalogueTellsAFunctionsOwnReadOfProjectsFromTheViewers(t *testing.T) {
	t.Parallel()
	ctx, conn := checkConnection(t, `
		create function public.probe_finds_a_project(wanted text) returns setof text
		language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
			select p.key from public.projects p where p.key = wanted and p.key = any((select public.dispatch_viewer_projects())::text[])
		$$;
		create function public.probe_reads_each_project(wanted text) returns setof text
		language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
			select p.key from public.projects p where lower(p.key) = lower(wanted) and p.key = any((select public.dispatch_viewer_projects())::text[])
		$$;
		grant execute on function public.probe_finds_a_project(text), public.probe_reads_each_project(text) to dispatch_app`)

	proof := func(call string) OwnerFunctionProof {
		return OwnerFunctionProof{Rows: []string{catalogueProject}, Calls: ownerCalls(call)}
	}
	faults, err := proveOwnerFunctions(ctx, conn, map[string]OwnerFunctionProof{
		"probe_finds_a_project":    proof(`select * from public.probe_finds_a_project('CAT')`),
		"probe_reads_each_project": proof(`select * from public.probe_reads_each_project('CAT')`),
	})
	if err != nil {
		t.Fatal(err)
	}

	if got := ownerFaultsOf(faults, "probe_finds_a_project"); len(got) != 0 {
		t.Errorf("a function that finds its project by key answers %v, want no fault", got)
	}
	if got := ownerFaultsOf(faults, "probe_reads_each_project"); len(got) != 1 || got[0].Table != "projects" || !got[0].Whole {
		t.Errorf("a function that reads each project answers %v, want one whole read of projects", got)
	}
}

func TestAnUnlistedOwnerFunctionFailsBothTheCatalogueAndProcessEnd(t *testing.T) {
	t.Parallel()
	ctx, conn := checkConnection(t, `
		create function public.probe_unlisted_owner_fn(wanted text) returns setof text
		language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
			select i.key from public.issues i where i.key = wanted
		$$;
		grant execute on function public.probe_unlisted_owner_fn(text) to dispatch_app`)

	catFaults, err := proveOwnerFunctions(ctx, conn, ownerFunctionProofs)
	if err != nil {
		t.Fatal(err)
	}
	if got := ownerFaultsOf(catFaults, "probe_unlisted_owner_fn"); len(got) != 1 || got[0].Refused == nil {
		t.Errorf("catalogue test answered %v for unlisted function, want one missing-call fault naming probe_unlisted_owner_fn", got)
	}

	report, err := checkStatementsWithProofs(ctx, conn, []requestStatement{
		{sql: "select * from public.probe_unlisted_owner_fn($1)", place: "prod.caller (caller.go:1)", args: []any{"S1"}, kept: true},
	}, nil, ownerFunctionProofs)
	if err != nil {
		t.Fatal(err)
	}
	if got := faultsOf(report.faults, "probe_unlisted_owner_fn"); !slices.ContainsFunc(got, func(f IndexFault) bool {
		return f.Refused != nil && strings.Contains(f.Refused.Error(), "no calls") && strings.Contains(f.String(), "probe_unlisted_owner_fn")
	}) {
		t.Errorf("process-end check answered %v for unlisted function, want a missing-catalogue fault naming probe_unlisted_owner_fn", got)
	}
}

// TestAStatementIsNotToldThatTheViewersListReadsEachProject: each of these functions finds a project by key and asks for the
// viewer's list, which reads every project. The statement calls one as its proof does, because a call that finds no row
// never asks for the list.
func TestAStatementIsNotToldThatTheViewersListReadsEachProject(t *testing.T) {
	t.Parallel()
	ctx, conn := checkConnection(t)
	rows := []string{catalogueProject, catalogueSession, catalogueIssues, catalogueArtifact, catalogueAsk}
	for _, function := range []string{"dispatch_read_project_rank_revision", "dispatch_session_ask_keys", "dispatch_title_writer_keys", "dispatch_writer_keys"} {
		report, err := checkStatementsWithProofs(ctx, conn, []requestStatement{
			{sql: ownerFunctionProofs[function].Calls[0].SQL, place: "prod.caller (caller.go:1)", kept: true},
		}, rows, ownerFunctionProofs)
		if err != nil {
			t.Fatal(err)
		}
		if got := faultsOf(report.faults, function); len(got) != 0 {
			t.Errorf("a statement that calls %s answers %v, want no fault", function, got)
		}
	}
}

func TestAWholeReadOnPurposeIsNotLaidOnAFunctionBesideIt(t *testing.T) {
	t.Parallel()
	ctx, conn := checkConnection(t)
	report, err := checkStatementsWithProofs(ctx, conn, []requestStatement{
		{sql: "select public.dispatch_session_content_visible($1), public.dispatch_search_sees_every_project()",
			place: "prod.caller (caller.go:1)", args: []any{"absent-session"}, kept: true},
	}, nil, ownerFunctionProofs)
	if err != nil {
		t.Fatal(err)
	}
	if got := faultsOf(report.faults, "dispatch_search_sees_every_project"); !slices.ContainsFunc(got, func(f IndexFault) bool { return f.Table == "projects" && f.Whole }) {
		t.Fatalf("the function that reads every project answered %v, so the statement shows no whole read to lay on another", got)
	}
	if got := faultsOf(report.faults, "dispatch_session_content_visible"); len(got) != 0 {
		t.Errorf("the function beside it answered %v, want no fault", got)
	}
	if !slices.ContainsFunc(report.deferred, func(d deferredFunction) bool {
		return d.function == "dispatch_session_content_visible" && d.table == "projects"
	}) {
		t.Errorf("the check left %+v to the catalogue, want how dispatch_session_content_visible reads projects", report.deferred)
	}
}

func TestAListedOwnerFunctionFailsProcessEndOnAFullReadArgumentAndDefersOnlyApprovedReasons(t *testing.T) {
	t.Parallel()
	ctx, conn := checkConnection(t, append(laterTablesClosed(), `
		create function public.probe_arg_dependent(mode text) returns setof text
		language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp as $$
		begin
			if mode = 'whole' then
				return query select i.key from public.issues i where lower(i.title) = 'never-matches';
			else
				return query select i.key from public.issues i where i.key = mode;
			end if;
		end
		$$;
		create function public.probe_listed_dynamic(wanted text) returns setof text
		language plpgsql stable security definer set search_path = pg_catalog, public, pg_temp as $$
		begin
			return query execute 'select i.key from public.issues i where i.key = $1' using wanted;
		end
		$$;
		create function public.probe_words(words text) returns setof text
		language sql stable security definer set search_path = pg_catalog, public, pg_temp as $$
			select s.id from public.search_items s where s.search @@ words::tsquery
		$$;
		grant execute on function public.probe_arg_dependent(text), public.probe_listed_dynamic(text), public.probe_words(text) to dispatch_app`)...)

	proofs := maps.Clone(ownerFunctionProofs)
	proofs["probe_arg_dependent"] = OwnerFunctionProof{
		Rows: []string{
			`insert into public.projects (key, name, default_assignee) values ('CAT', 'catalogue', 'a') on conflict do nothing`,
			`insert into public.issues (key, project_key, number, title, created_by, rank) values ('CAT-1', 'CAT', 1, 'indexed', '{"kind":"user","id":"a"}'::jsonb, 'r000001') on conflict do nothing`,
		},
		Calls: []OwnerFunctionCall{
			{SQL: `select * from public.probe_arg_dependent($1)`, Args: []any{"CAT-1"}},
		},
	}
	proofs["probe_listed_dynamic"] = OwnerFunctionProof{
		Rows: []string{
			`insert into public.projects (key, name, default_assignee) values ('CAT', 'catalogue', 'a') on conflict do nothing`,
			`insert into public.issues (key, project_key, number, title, created_by, rank) values ('CAT-1', 'CAT', 1, 'indexed', '{"kind":"user","id":"a"}'::jsonb, 'r000001') on conflict do nothing`,
		},
		Calls: []OwnerFunctionCall{
			{SQL: `select * from public.probe_listed_dynamic($1)`, Args: []any{"CAT-1"}},
		},
		Tables: []string{"issues"},
	}

	proofs["probe_words"] = OwnerFunctionProof{
		Rows: []string{catalogueProject, catalogueSession, catalogueIssues, catalogueArtifact, catalogueAsk, catalogueComments, catalogueMessages,
			`insert into public.search_items (kind, id, project_key, subject_project, author, written_at, node_kind, node_id, text, search)
			select item.kind, item.id, 'CAT', 'CAT', jsonb_build_object('kind', item.author_kind, 'id', item.author), now(), item.kind, item.id, 'catalogueword', 'catalogueword'
			from (values ('issue', 'CAT-1', 'user', 'a'), ('document', '` + catalogueArtifactID + `', 'user', 'a'),
				('comment', '` + catalogueStatusCommentID + `', 'system', 'parent-status-rule'), ('ask', '` + catalogueAskID + `', 'session', 'cat-session'),
				('message', '` + catalogueMessageID + `', 'user', 'a')) item(kind, id, author_kind, author) on conflict do nothing`},
		Calls: ownerCalls(`select * from public.probe_words('catalogueword')`),
	}

	catFaults, err := proveOwnerFunctions(ctx, conn, proofs)
	if err != nil {
		t.Fatal(err)
	}
	for _, fn := range []string{"probe_arg_dependent", "probe_listed_dynamic", "probe_words"} {
		if got := ownerFaultsOf(catFaults, fn); len(got) != 0 {
			t.Fatalf("listed control function %s failed catalogue proof: %v", fn, got)
		}
	}

	t.Run("full-read argument still fails at process end", func(t *testing.T) {
		report, err := checkStatementsWithProofs(ctx, conn, []requestStatement{
			{sql: "select * from public.probe_arg_dependent($1)", place: "prod.caller (caller.go:1)", args: []any{"whole"}, kept: true},
		}, nil, proofs)
		if err != nil {
			t.Fatal(err)
		}
		if got := faultsOf(report.faults, "probe_arg_dependent"); len(got) != 1 || got[0].Table != "issues" || !got[0].Whole {
			t.Errorf("listed function with full-read argument answered %v, want whole-read fault on issues", got)
		}
	})

	t.Run("words that only exclude defer to the catalogue, and an unlisted function still fails", func(t *testing.T) {
		unlisted := maps.Clone(proofs)
		delete(unlisted, "probe_words")
		sent := []requestStatement{{sql: "select * from public.probe_words($1)", place: "prod.caller (caller.go:1)", args: []any{"!'neverheld'"}, kept: true}}
		for _, row := range []struct {
			name   string
			proofs map[string]OwnerFunctionProof
			fault  bool
		}{{"listed", proofs, false}, {"unlisted", unlisted, true}} {
			report, err := checkStatementsWithProofs(ctx, conn, sent, nil, row.proofs)
			if err != nil {
				t.Fatal(err)
			}
			whole := slices.ContainsFunc(faultsOf(report.faults, "probe_words"), func(f IndexFault) bool { return f.Table == "search_items" && f.Whole })
			deferred := slices.ContainsFunc(report.deferred, func(d deferredFunction) bool {
				return d.function == "probe_words" && d.table == "search_items" && strings.Contains(d.reason, "names no word")
			})
			if whole != row.fault || deferred == row.fault {
				t.Errorf("%s: whole read is a fault %t and deferred %t, want a fault %t: %v", row.name, whole, deferred, row.fault, report.faults)
			}
		}
	})

	t.Run("deferrable reasons defer to catalogue proof without fault", func(t *testing.T) {
		report, err := checkStatementsWithProofs(ctx, conn, []requestStatement{
			{sql: "select * from public.probe_arg_dependent($1)", place: "prod.caller (caller.go:1)", args: []any{"NO-SUCH-ROW"}, kept: true},
			{sql: "select i.key from public.issues i where i.key = $1 and exists (select from public.probe_arg_dependent($1))", place: "prod.caller (caller.go:2)", args: []any{"NO-SUCH-ROW"}, kept: true},
			{sql: "select * from public.probe_listed_dynamic($1)", place: "prod.caller (caller.go:3)", args: []any{"NO-SUCH-ROW"}, kept: true},
		}, nil, proofs)
		if err != nil {
			t.Fatal(err)
		}
		if len(report.faults) != 0 {
			t.Errorf("listed deferrable calls answered faults %v, want none", report.faults)
		}
		hasDeferred := func(fn, want string) bool {
			return slices.ContainsFunc(report.deferred, func(d deferredFunction) bool {
				return d.function == fn && strings.Contains(d.reason, want)
			})
		}
		if len(report.deferred) != 4 ||
			!hasDeferred("probe_arg_dependent", "found no row") ||
			!hasDeferred("probe_arg_dependent", "also reads the table itself") ||
			!hasDeferred("probe_listed_dynamic", "executes SQL that it builds") ||
			!hasDeferred("probe_listed_dynamic", "found no row") {
			t.Errorf("deferred = %+v, want 4 entries covering found no row, also reads the table itself, and builds SQL", report.deferred)
		}
	})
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
		{Table: "small", Closed: true},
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
}

func TestAStatementThatLosesItsSearchIsAdmittedOnlyByItsSenderAndItsTable(t *testing.T) {
	t.Parallel()
	listed := map[string][]string{"internal/dispatch/api.readParts": {"artifacts"}}
	const sender = "internal/dispatch/api.readParts (parts.go:12)"
	for _, row := range []struct {
		name  string
		fault IndexFault
		want  bool
	}{
		{"a listed table read whole", IndexFault{Place: sender, Table: "artifacts", Whole: true}, true},
		{"a listed table searched without its key", IndexFault{Place: sender, Table: "artifacts", Without: []string{"id"}}, true},
		{"another table", IndexFault{Place: sender, Table: "issues", Whole: true}, false},
		{"another sender", IndexFault{Place: "internal/dispatch/api.readPartsAgain (parts.go:40)", Table: "artifacts", Whole: true}, false},
		{"a table that gives no row", IndexFault{Place: sender, Table: "artifacts", Closed: true}, false},
		{"an answer that proves nothing", IndexFault{Place: sender, Table: "artifacts", Refused: errors.New("no plan")}, false},
		{"plans that a person has to read", IndexFault{Place: sender, Table: "artifacts", Check: true}, false},
		{"a function of the owner", IndexFault{Place: sender, Table: "artifacts", Function: "reader", Whole: true}, false},
	} {
		if got := beforeTheOwnerReads(row.fault, listed); got != row.want {
			t.Errorf("%s: admitted=%t, want %t", row.name, got, row.want)
		}
	}
}

const (
	indexCheckChildEnv     = "STORETEST_INDEX_CHECK_CHILD"
	testsAloneChildEnv     = "STORETEST_TESTS_ALONE_CHILD"
	catalogueDeferChildEnv = "STORETEST_CATALOGUE_DEFER_CHILD"
	indexCheckChildTimeout = 5 * time.Minute
	silentRoute            = "GET /index-check/silent"
	sendingRoute           = "GET /index-check/sending"
)

func TestAProcessEndsWithOneWhereARequestLosesAnIndexAndEveryTestPasses(t *testing.T) {
	t.Parallel()
	pool := Open(t).Pool
	requirePolicyOn(t, pool, "issues")
	requireJudgedProcesses(t, pool)
	for _, child := range []struct {
		control string
		exits   int
	}{
		{lostIssueControl, 1},
		{keptIssueControl, 0},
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
			for _, want := range []string{"lost index: issues is searched without key", "store.SendRequestStatementForTest (testhooks.go:"} {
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
	if err := sendControlFromServer(ctx, request.Pool, controlStatements(t)[control]); err != nil {
		t.Fatalf("send the control %q: %v", control, err)
	}
}

const inAFill = "in a Fill"

func TestAProcessCountsCatalogueDeferredFunctionsAndKeepsBothFactsInEvidence(t *testing.T) {
	t.Parallel()
	requirePolicyOn(t, Open(t).Pool, "agent_sessions")
	for _, sent := range []string{"in a test", inAFill} {
		t.Run(sent, func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			passed, exits, output := evidenceChild(t, "TestAProcessCountsCatalogueDeferredFunctionsChild", directory, catalogueDeferChildEnv+"="+sent)
			if !passed || exits != 0 {
				t.Fatalf("the child ended with %d, its test passed: %t, want a pass and 0:\n%s", exits, passed, output)
			}
			if !strings.Contains(output, "1 proved by the function catalogue") {
				t.Errorf("the child summary did not count the catalogue-deferred function:\n%s", output)
			}
			evidence := readEvidenceFile(t, directory, "process.json")
			if len(evidence.Faults) != 0 {
				t.Errorf("the process evidence recorded faults %+v, want none", evidence.Faults)
			}
			if len(evidence.Statements) != 1 || !slices.Equal(evidence.Statements[0].OwnerFunctions, []string{"dispatch_session_visible"}) || len(evidence.Statements[0].CallReads) == 0 {
				t.Errorf("the process evidence did not keep the observed call reads: %+v", evidence.Statements)
			}
			if len(evidence.DeferredToCatalogue) != 1 || evidence.DeferredToCatalogue[0].Function != "dispatch_session_visible" || evidence.DeferredToCatalogue[0].Table != "agent_sessions" {
				t.Errorf("the process evidence did not keep the deferred catalogue fact: %+v", evidence.DeferredToCatalogue)
			}
		})
	}
}

func TestAProcessCountsCatalogueDeferredFunctionsChild(t *testing.T) {
	sent := os.Getenv(catalogueDeferChildEnv)
	if sent == "" {
		t.Skip(catalogueDeferChildEnv + " is not set: this test is the child of TestAProcessCountsCatalogueDeferredFunctionsAndKeepsBothFactsInEvidence")
	}
	send := func(ctx context.Context, request *store.Store) error {
		ctx = store.WithOwnerRules(requestContext(ctx), sendingRoute, nil)
		return store.SendRequestStatementForTest(ctx, request.Pool, `select public.dispatch_session_visible($1)`, "absent-session")
	}
	if sent == inAFill {
		OpenFilled(t, Filled{Key: "a request of its Fill", Fill: func(ctx context.Context, database *store.Store) error {
			closeRequest := func() {}
			request := RequestClosedBy(t, database, func(step func()) { closeRequest = step })
			defer closeRequest()
			return send(ctx, request)
		}})
		return
	}
	if err := send(t.Context(), Request(t, Open(t))); err != nil {
		t.Fatalf("send listed owner-run function call: %v", err)
	}
}

func TestIsTestSenderClassifiesByFileAndTestPackage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		function, file string
		want           bool
	}{
		{"test file in api", "github.com/sjawhar/envoy/internal/dispatch/api.TestFoo", "foo_test.go", true},
		{"helper in external test file", "github.com/sjawhar/envoy/internal/dispatch/store_test.seedRow", "seed_test.go", true},
		{"test file in storetest", "github.com/sjawhar/envoy/internal/dispatch/store/storetest.sendControl", "request_indexes_test.go", true},
		{"non-test file in storetest", "github.com/sjawhar/envoy/internal/dispatch/store/storetest.Open", "storetest.go", true},
		{"subpackage of storetest", "github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep.Run", "lockstep.go", true},
		{"explain helper of the tests", "github.com/sjawhar/envoy/internal/explaintest.analyzedPlan", "explaintest.go", true},
		{"production store test helper", "github.com/sjawhar/envoy/internal/dispatch/store.SendRequestStatementForTest", "testhooks.go", false},
		{"production function with Test prefix", "github.com/sjawhar/envoy/internal/dispatch/api.TestPrefixHelper", "issues.go", false},
		{"production refs reader", "github.com/sjawhar/envoy/internal/dispatch/refs.heldBlockParentDifferences", "held_document_blocks.go", false},
		{"unknown frame fails closed", "", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := isTestSender(tc.function, tc.file); got != tc.want {
				t.Errorf("isTestSender(%q, %q) = %t, want %t", tc.function, tc.file, got, tc.want)
			}
		})
	}
}

func TestAProcessSkipsStatementsSentByTestsAloneAndJudgesServerSenders(t *testing.T) {
	t.Parallel()
	pool := Open(t).Pool
	requirePolicyOn(t, pool, closedControlTable)
	requireJudgedProcesses(t, pool)
	for _, child := range []struct {
		name, mode, wantSummary, wantTestsAlone string
		exits                                   int
		wantSendingSilent                       bool
	}{
		{
			name:              "test-only closed read passes",
			mode:              "test-only",
			wantSummary:       "0 statements sent as dispatch_app, 1 sent by tests alone",
			wantTestsAlone:    "1 sent by tests alone",
			exits:             0,
			wantSendingSilent: true,
		},
		{
			name:              "same SQL test first then production fails naming production sender",
			mode:              "test-then-production",
			wantSummary:       "1 statements sent as dispatch_app",
			wantTestsAlone:    "0 sent by tests alone",
			exits:             1,
			wantSendingSilent: false,
		},
		{
			name:              "production function called from test fails as before",
			mode:              "production-only",
			wantSummary:       "1 statements sent as dispatch_app",
			wantTestsAlone:    "0 sent by tests alone",
			exits:             1,
			wantSendingSilent: false,
		},
		{
			name:              "production function through test Queryer wrapper fails naming production sender",
			mode:              "production-through-test-wrapper",
			wantSummary:       "1 statements sent as dispatch_app",
			wantTestsAlone:    "0 sent by tests alone",
			exits:             1,
			wantSendingSilent: false,
		},
	} {
		t.Run(child.name, func(t *testing.T) {
			t.Parallel()
			stdout, stderr, err := testwait.RunChild(t, os.Args[0], indexCheckChildTimeout, "^TestAProcessSkipsStatementsSentByTestsAloneChild$",
				testsAloneChildEnv+"="+child.mode)
			exits := 0
			if exited := (*exec.ExitError)(nil); errors.As(err, &exited) {
				exits = exited.ExitCode()
			} else if err != nil {
				t.Fatalf("run the child: %v", err)
			}
			if !strings.Contains(stdout, "--- PASS: TestAProcessSkipsStatementsSentByTestsAloneChild (") {
				t.Fatalf("the child's test did not pass, so its exit code says nothing of the check:\n%s\nstderr:\n%s", stdout, stderr)
			}
			if exits != child.exits {
				t.Errorf("the child ended with %d, want %d:\n%s", exits, child.exits, stderr)
			}
			var summary, named, silent string
			for line := range strings.Lines(stderr) {
				if strings.HasPrefix(line, "storetest: request index check: ") {
					summary += line
				}
				if strings.HasPrefix(line, "storetest: FAIL: ") {
					named += line
				}
				if strings.Contains(line, "mounted routes that sent no statement") {
					silent += line
				}
			}
			if !strings.Contains(summary, child.wantSummary) || !strings.Contains(summary, child.wantTestsAlone) {
				t.Errorf("the child printed summary %q, want %q and %q", summary, child.wantSummary, child.wantTestsAlone)
			}
			if child.exits == 0 {
				if named != "" {
					t.Errorf("the child reported faults %q for a tests-alone closed read, want none", named)
				}
			} else {
				for _, want := range []string{"CLOSED:", closedControlTable, "store.SendRequestStatementForTest (testhooks.go:"} {
					if !strings.Contains(named, want) {
						t.Errorf("the child named faults %q, want %q", named, want)
					}
				}
				if strings.Contains(named, "request_indexes_test.go") {
					t.Errorf("the child attributed the fault to the test file instead of the production sender: %q", named)
				}
			}
			if !strings.Contains(silent, silentRoute) || strings.Contains(silent, sendingRoute) != child.wantSendingSilent {
				t.Errorf("the child named silent routes %q, want %q and sendingRoute silent=%t", silent, silentRoute, child.wantSendingSilent)
			}
		})
	}
}

func TestAProcessSkipsStatementsSentByTestsAloneChild(t *testing.T) {
	mode := os.Getenv(testsAloneChildEnv)
	if mode == "" {
		t.Skip(testsAloneChildEnv + " is not set: this test is the child of TestAProcessSkipsStatementsSentByTestsAloneAndJudgesServerSenders")
	}
	request := Request(t, Open(t))
	sql := controlStatements(t)[closedControl]
	store.NoteMountedRoute(silentRoute)
	store.NoteMountedRoute(sendingRoute)
	routed := store.WithOwnerRules(requestContext(t.Context()), sendingRoute, nil)
	switch mode {
	case "test-only":
		for range 2 {
			if err := allowClosedPrivilegeError(sendControl(routed, request.Pool, sql)); err != nil {
				t.Fatalf("send test-only closed read: %v", err)
			}
		}
	case "test-then-production":
		if err := allowClosedPrivilegeError(sendControl(requestContext(t.Context()), request.Pool, sql)); err != nil {
			t.Fatalf("send test closed read first: %v", err)
		}
		if err := allowClosedPrivilegeError(sendControlFromServer(routed, request.Pool, sql)); err != nil {
			t.Fatalf("send production closed read second: %v", err)
		}
	case "production-only":
		if err := allowClosedPrivilegeError(sendControlFromServer(routed, request.Pool, sql)); err != nil {
			t.Fatalf("send production closed read: %v", err)
		}
	case "production-through-test-wrapper":
		if err := allowClosedPrivilegeError(sendControlFromServer(routed, forwardingQueryer{Queryer: request.Pool}, sql)); err != nil {
			t.Fatalf("send production closed read through test wrapper: %v", err)
		}
	default:
		t.Fatalf("unknown child mode %q", mode)
	}
}

func TestAStatementOfATransactionNamesWhoSentIt(t *testing.T) {
	t.Parallel()
	request := requestStoreWithOwnerRunControls(t)
	ctx, sent := WithOwnRequestStatements(requestContext(t.Context()))
	if err := pgx.BeginFunc(ctx, request.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, "select 1"); err != nil {
			return err
		}
		return store.SendRequestStatementForTest(ctx, tx, "select 2")
	}); err != nil {
		t.Fatalf("send in a transaction: %v", err)
	}
	first := &pgx.Batch{}
	first.Queue("select 3")
	snapshot, err := request.Pool.ReadSnapshot(ctx, first)
	if err != nil {
		t.Fatalf("send with the begin of a snapshot: %v", err)
	}
	snapshot.Release(ctx)

	server, testsOnly := sent.serverStatements()
	if testsOnly != 2 || len(server) != 1 || !strings.HasPrefix(server[0].place, "internal/dispatch/store.SendRequestStatementForTest (testhooks.go:") {
		t.Errorf("the server sent %+v and the test %d statements, want one of SendRequestStatementForTest and two of the test", server, testsOnly)
	}
}

func TestPromotingATestStatementToAProductionSenderKeepsProductionPlaceAndArguments(t *testing.T) {
	t.Parallel()
	request := requestStoreWithOwnerRunControls(t)
	ctx, sent := WithOwnRequestStatements(requestContext(t.Context()))
	testRouted := store.WithOwnerRules(ctx, silentRoute, nil)
	prodRouted := store.WithOwnerRules(ctx, sendingRoute, nil)
	const (
		goodSQL     = "select count(*) from arch_good($1)"
		badSQL      = "select count(*) from arch_bad($1)"
		onlyTestSQL = "select 1"
	)

	var found int
	for _, sql := range []string{goodSQL, badSQL} {
		if err := request.Pool.QueryRow(testRouted, sql, "absent-test-word").Scan(&found); err != nil {
			t.Fatalf("test-first call %s: %v", sql, err)
		}
	}
	for _, sql := range []string{goodSQL, badSQL} {
		if err := store.SendRequestStatementForTest(prodRouted, request.Pool, sql, searchedWord); err != nil {
			t.Fatalf("production call %s: %v", sql, err)
		}
	}
	if err := request.Pool.QueryRow(ctx, goodSQL, "later-test-word").Scan(&found); err != nil {
		t.Fatalf("later test call: %v", err)
	}
	if err := store.SendRequestStatementForTest(prodRouted, request.Pool, goodSQL, "later-prod-word"); err != nil {
		t.Fatalf("later production call: %v", err)
	}
	if err := request.Pool.QueryRow(ctx, onlyTestSQL).Scan(&found); err != nil {
		t.Fatalf("test-only query: %v", err)
	}

	server, testsOnly := sent.serverStatements()
	if testsOnly != 1 || len(server) != 2 {
		t.Fatalf("serverStatements() returned %d server and %d tests-alone, want 2 and 1", len(server), testsOnly)
	}
	for _, stmt := range server {
		if stmt.testOnly || !stmt.kept || !slices.Equal(stmt.args, []any{searchedWord}) {
			t.Errorf("promoted statement %q has testOnly=%t kept=%t args=%v, want production arg %q", stmt.sql, stmt.testOnly, stmt.kept, stmt.args, searchedWord)
		}
		if !strings.Contains(stmt.place, "store.SendRequestStatementForTest (testhooks.go:") {
			t.Errorf("promoted statement %q has place %q, want production sender", stmt.sql, stmt.place)
		}
		if !slices.Equal(stmt.routes, []string{sendingRoute}) {
			t.Errorf("promoted statement %q has routes %q, want [%q] alone", stmt.sql, stmt.routes, sendingRoute)
		}
	}

	report := sent.judge(t, []string{issuesToSearch, ownerRunControls})
	if got := faultsOf(report.faults, "arch_good"); len(got) != 0 {
		t.Errorf("arch_good answered %v, want no fault: production argument %q must not be lost or poisoned by the earlier test call", got, searchedWord)
	}
	if got := faultsOf(report.faults, "arch_bad"); len(got) != 1 || got[0].Table != "issues" || !got[0].Whole || got[0].Refused != nil ||
		!strings.Contains(got[0].Place, "store.SendRequestStatementForTest (testhooks.go:") {
		t.Errorf("arch_bad answered %v, want one whole-table fault on issues attributed to the production sender", got)
	}
	if len(report.faults) != 1 {
		t.Errorf("the check answered %d faults, want 1: %v", len(report.faults), report.faults)
	}
}

func TestAnEventKeyFunctionMayReadOnlyTheProjectsWhole(t *testing.T) {
	outside := OwnerFunctionFault{Function: "dispatch_unlisted_event_keys", Table: "projects", Whole: true}
	faults, want := []OwnerFunctionFault{outside}, []OwnerFunctionFault{outside}
	for _, function := range store.EventKeyFunctionsForTest() {
		events := OwnerFunctionFault{Function: function, Table: "events", Whole: true}
		faults = append(faults, OwnerFunctionFault{Function: function, Table: "projects", Whole: true}, events)
		want = append(want, events)
	}
	if kept, err := withoutExceptedReads(faults, indexExceptions); err != nil || !slices.Equal(kept, want) {
		t.Errorf("the exceptions keep the faults %v, %v, want %v", kept, err, want)
	}
}
