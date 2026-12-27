package storetest

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	builtKeyControl  = "6 coalesce: must be LOST"
	fencedKeyControl = "8 coalesce made first, offset 0: must pass"
	plainKeyControl  = "9 plain key: must pass"
	closedControl    = "15 a direct read of a table of the server: must be CLOSED"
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
	for _, at := range []string{builtKeyControl, fencedKeyControl, plainKeyControl, closedControl} {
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

	report := sent.judge(t)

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
	})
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
	})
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
		b.Queue("", controls[plainKeyControl], controlArguments(controls[plainKeyControl])...)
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
	want := []string{controls[plainKeyControl], controls[fencedKeyControl]}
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
	})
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

func TestAnIndexExceptionAdmitsOnlyTheReadThatItNames(t *testing.T) {
	t.Parallel()
	faults := []IndexFault{
		{Table: "small", Whole: true},
		{Table: "small", Refused: errors.New("no row")},
		{Table: "small", Closed: true, Place: "api.sender (file.go:1)"},
		{Table: "large", Whole: true},
		{Refused: errors.New("no plan")},
	}

	kept, err := withoutExceptions(faults, []indexException{
		{table: "small", reason: "one row for each setting", sizeBound: "20 rows"},
	})

	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 4 || kept[0].Refused == nil || !kept[1].Closed || kept[2].Table != "large" || kept[3].Table != "" {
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
	}{{"api.sender", 4}, {"api.send", 5}} {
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
	testsAloneChildEnv     = "STORETEST_TESTS_ALONE_CHILD"
	indexCheckChildTimeout = 5 * time.Minute
	silentRoute            = "GET /index-check/silent"
	sendingRoute           = "GET /index-check/sending"
	lostKey                = "lost index: issues is searched without key"
	closedReadMode         = "production-closed"
)

func TestAProcessEndsWithOneWhereARequestLosesAnIndexAndEveryTestPasses(t *testing.T) {
	t.Parallel()
	for _, child := range []struct {
		control string
		exits   int
	}{
		{builtKeyControl, 1},
		{plainKeyControl, 0},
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
			for _, want := range []string{lostKey, "store.SendRequestStatementForTest (testhooks.go:"} {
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

func TestIsTestSenderClassifiesByFileAndStoretestPackage(t *testing.T) {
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
	for _, child := range []struct {
		name, mode, wantSummary, wantTestsAlone string
		wantFault                               string
		exits                                   int
		wantSendingSilent                       bool
	}{
		{
			name:              "test-only lost read passes",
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
			wantFault:         lostKey,
			exits:             1,
			wantSendingSilent: false,
		},
		{
			name:              "production function called from test fails as before",
			mode:              "production-only",
			wantSummary:       "1 statements sent as dispatch_app",
			wantTestsAlone:    "0 sent by tests alone",
			wantFault:         lostKey,
			exits:             1,
			wantSendingSilent: false,
		},
		{
			name:              "production function through test Queryer wrapper fails naming production sender",
			mode:              "production-through-test-wrapper",
			wantSummary:       "1 statements sent as dispatch_app",
			wantTestsAlone:    "0 sent by tests alone",
			wantFault:         lostKey,
			exits:             1,
			wantSendingSilent: false,
		},
		{
			name:              "production function that reads a table of the server fails",
			mode:              closedReadMode,
			wantSummary:       "1 statements sent as dispatch_app",
			wantTestsAlone:    "0 sent by tests alone",
			wantFault:         "CLOSED: search_items",
			exits:             1,
			wantSendingSilent: false,
		},
	} {
		t.Run(child.name, func(t *testing.T) {
			t.Parallel()
			if child.mode == closedReadMode {
				requirePolicyOn(t, Open(t).Pool, "search_items")
			}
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
					t.Errorf("the child reported faults %q for a tests-alone lost read, want none", named)
				}
			} else {
				for _, want := range []string{child.wantFault, "store.SendRequestStatementForTest (testhooks.go:"} {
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
	controls := controlStatements(t)
	sql := controls[builtKeyControl]
	store.NoteMountedRoute(silentRoute)
	store.NoteMountedRoute(sendingRoute)
	routed := store.WithOwnerRules(requestContext(t.Context()), sendingRoute, nil)
	switch mode {
	case "test-only":
		for range 2 {
			if err := sendControl(routed, request.Pool, sql); err != nil {
				t.Fatalf("send test-only lost read: %v", err)
			}
		}
	case "test-then-production":
		if err := sendControl(requestContext(t.Context()), request.Pool, sql); err != nil {
			t.Fatalf("send test lost read first: %v", err)
		}
		if err := sendControlFromServer(routed, request.Pool, sql); err != nil {
			t.Fatalf("send production lost read second: %v", err)
		}
	case "production-only":
		if err := sendControlFromServer(routed, request.Pool, sql); err != nil {
			t.Fatalf("send production lost read: %v", err)
		}
	case "production-through-test-wrapper":
		if err := sendControlFromServer(routed, forwardingQueryer{Queryer: request.Pool}, sql); err != nil {
			t.Fatalf("send production lost read through test wrapper: %v", err)
		}
	case closedReadMode:
		if err := allowClosedPrivilegeError(sendControlFromServer(routed, request.Pool, controls[closedControl])); err != nil {
			t.Fatalf("send production closed read: %v", err)
		}
	default:
		t.Fatalf("unknown child mode %q", mode)
	}
}

func TestPromotingATestStatementToAProductionSenderKeepsProductionPlace(t *testing.T) {
	t.Parallel()
	request := Request(t, Open(t))
	ctx, sent := WithOwnRequestStatements(requestContext(t.Context()))
	const promotedSQL, onlyTestSQL = "select length($1::text)", "select 1"

	var found int
	if err := request.Pool.QueryRow(ctx, promotedSQL, "word").Scan(&found); err != nil {
		t.Fatalf("test-first call: %v", err)
	}
	if err := store.SendRequestStatementForTest(ctx, request.Pool, promotedSQL, "word"); err != nil {
		t.Fatalf("production call: %v", err)
	}
	if err := request.Pool.QueryRow(ctx, promotedSQL, "word").Scan(&found); err != nil {
		t.Fatalf("later test call: %v", err)
	}
	if err := request.Pool.QueryRow(ctx, onlyTestSQL).Scan(&found); err != nil {
		t.Fatalf("test-only query: %v", err)
	}

	server, testsOnly := sent.serverStatements()
	if testsOnly != 1 || len(server) != 1 {
		t.Fatalf("serverStatements() returned %d server and %d tests-alone, want 1 and 1", len(server), testsOnly)
	}
	if promoted := server[0]; promoted.sql != promotedSQL || promoted.testOnly || !strings.Contains(promoted.place, "store.SendRequestStatementForTest (testhooks.go:") {
		t.Errorf("the promoted statement is %+v, want %q at its production sender", promoted, promotedSQL)
	}
}
