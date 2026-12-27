package storetest

import (
	"context"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// IndexFault is one reason why a request's statement does not pass the index check. It holds no bound value.
//
// Where Refused is not nil, nothing was proved: Postgres has no plan for the statement or the check cannot read which
// functions it calls (Table is empty), or Table holds too few rows in the check's database. Where Closed is true, the
// statement reads or writes Table, whose policy for store.RequestRole is false: Postgres gives it no row and no error.
// Where Check is true, nothing was lost for certain: the request's plan looks into Table fewer times than the owner's,
// and each of its lookups keeps the columns of one of the owner's, so a person has to read both plans. Otherwise a
// search was lost: only the request reads Table whole, or it searches Table without the columns of the owner's Index
// Cond in Without.
type IndexFault struct {
	Table      string
	Without    []string
	Whole      bool
	Check      bool
	Closed     bool
	Refused    error
	Bitmaps    []string
	Place, SQL string
	Statements int
}

func (f IndexFault) String() string {
	var what string
	switch {
	case f.Refused != nil && f.Table != "":
		what = fmt.Sprintf("not proved: a plan reads %s: %v", f.Table, f.Refused)
	case f.Refused != nil:
		what = fmt.Sprintf("not judged: %v", f.Refused)
	case f.Closed:
		what = fmt.Sprintf("CLOSED: %s is a table of the server: its policy for %s is false, so the statement gets no row and no error", f.Table, store.RequestRole)
	case f.Check:
		what = fmt.Sprintf("CHECK: the request's plan looks into %s fewer times than the owner's, and each of its lookups is sound, with bitmap scans %s", f.Table, strings.Join(f.Bitmaps, " and "))
	case f.Whole:
		what = fmt.Sprintf("lost index: %s is read whole, with bitmap scans %s", f.Table, strings.Join(f.Bitmaps, " and "))
	default:
		what = fmt.Sprintf("lost index: %s is searched without %s, with bitmap scans %s", f.Table, strings.Join(f.Without, ", "), strings.Join(f.Bitmaps, " and "))
	}
	return fmt.Sprintf("%s | %d statements, the first at %s | %s", what, f.Statements, f.Place, excerpt(f.SQL))
}

const excerptShown = 240

func excerpt(sql string) string {
	text := []rune(strings.Join(strings.Fields(sql), " "))
	if len(text) <= excerptShown {
		return string(text)
	}
	return string(text[:excerptShown]) + "…"
}

// LostIndexes plans each statement as the tables' owner and as store.RequestRole, with bitmap scans off and on, on a
// new migrated database whose protected tables look large to the planner, and answers each fault (IndexFault). All of
// it is rolled back.
//
// It first stores its own rows, until each protected table holds at least 100. A table that its primary key and a check
// hold to one row gets that row, and no read of it is a loss. Before it judges, the check proves its controls on the
// same database, and fails t where one gives another answer. Only an empty answer means no fault. LostIndexes logs each
// statement that Postgres has no plan for and each control that is not applicable, and fails t where there is no other
// statement to judge.
func (s *RequestStatements) LostIndexes(t testing.TB) []IndexFault {
	t.Helper()
	return s.judge(t).faults
}

func (s *RequestStatements) judge(t testing.TB) indexReport {
	t.Helper()
	statements := s.all()
	if len(statements) == 0 {
		t.Fatalf("storetest: no statement was sent as %s under this context, so there is none to judge", store.RequestRole)
	}
	ready(t)
	end, bounded := testdb.ConnectEnd(t)
	report, err := judgeRequestStatements(testwait.Context(t), statements, end, bounded)
	if err != nil {
		t.Fatalf("storetest: judge the request statements: %v", err)
	}
	for _, control := range report.notApplicable {
		t.Logf("storetest: %s", control)
	}
	for _, line := range report.oneRow.lines() {
		t.Logf("storetest: %s", line)
	}
	for _, skipped := range report.skipped {
		t.Logf("storetest: %s", skipped)
	}
	if report.skips() == len(statements) {
		t.Fatalf("storetest: Postgres has a plan for none of the %d statements sent as %s under this context, so there is none to judge", len(statements), store.RequestRole)
	}
	return report
}

// firstJudgedServer is PostgreSQL 18.7, the first that drops an index condition which applies a leaky function to a value
// of an outer query under a policy (CVE-2026-116327). An older server keeps the condition and so hides the loss.
const firstJudgedServer = 180007

type indexReport struct {
	server        string
	tooOld        bool
	faults        []IndexFault
	unseen        []string
	skipped       []skippedStatements
	notApplicable []string
	oneRow        oneRowReads
}

type oneRowRead struct {
	schema string
	sent   map[string]bool
}

type oneRowReads map[string]oneRowRead

func (r oneRowReads) add(table string, rows tableRows, statement requestStatement) {
	if _, held := r[table]; !held {
		r[table] = oneRowRead{schema: rows.oneRow, sent: map[string]bool{}}
	}
	r[table].sent[statement.sql] = true
}

func (r oneRowReads) lines() []string {
	var lines []string
	for _, table := range slices.Sorted(maps.Keys(r)) {
		lines = append(lines, fmt.Sprintf("%s holds one row by its schema, %s: %d statements read it, and no read of it is a loss", table, r[table].schema, len(r[table].sent)))
	}
	return lines
}

type skippedStatements struct {
	reason     string
	first      requestStatement
	statements int
}

func (s skippedStatements) String() string {
	return fmt.Sprintf("SKIPPED: %s | %d statements, the first at %s | %s", s.reason, s.statements, s.first.place, excerpt(s.first.sql))
}

func (r *indexReport) skip(statement requestStatement, reason string) {
	for index := range r.skipped {
		if r.skipped[index].reason == reason {
			r.skipped[index].statements++
			return
		}
	}
	r.skipped = append(r.skipped, skippedStatements{reason: reason, first: statement, statements: 1})
}

func (r indexReport) skips() int {
	skips := 0
	for _, skipped := range r.skipped {
		skips += skipped.statements
	}
	return skips
}

type indexException struct{ table, reason, sizeBound string }

var indexExceptions []indexException

func withoutExceptions(faults []IndexFault, exceptions []indexException) (kept []IndexFault, err error) {
	for _, exception := range exceptions {
		if exception.table == "" || exception.reason == "" || exception.sizeBound == "" {
			return nil, fmt.Errorf("the exception of the table %q must name it, its reason and the bound of the table's size", exception.table)
		}
	}
	for _, fault := range faults {
		if !slices.ContainsFunc(exceptions, func(exception indexException) bool {
			return exception.table == fault.Table && !fault.Closed && fault.Refused == nil
		}) {
			kept = append(kept, fault)
		}
	}
	return kept, nil
}

type closedUse struct{ table, sender, reason string }

var closedOnPurpose []closedUse

func withoutClosedOnPurpose(faults []IndexFault, uses []closedUse) (kept []IndexFault, err error) {
	for _, use := range uses {
		if use.table == "" || use.sender == "" || use.reason == "" {
			return nil, fmt.Errorf("the use of the closed table %q by %q must name both and its reason", use.table, use.sender)
		}
	}
	for _, fault := range faults {
		if !fault.Closed || !slices.ContainsFunc(uses, func(use closedUse) bool {
			return use.table == fault.Table && strings.HasPrefix(fault.Place, use.sender+" (")
		}) {
			kept = append(kept, fault)
		}
	}
	return kept, nil
}

func checkRequestIndexes(bound time.Time, w io.Writer) bool {
	statements, testsOnly := processStatements.serverStatements()
	if len(statements) == 0 && testsOnly == 0 {
		return true
	}
	if len(statements) == 0 {
		fmt.Fprintf(w, "storetest: request index check: 0 statements sent as %s, %d sent by tests alone\n",
			store.RequestRole, testsOnly)
		if silent := silentRoutes(); len(silent) > 0 {
			fmt.Fprintf(w, "storetest: the request index check says nothing of the %d mounted routes that sent no statement as %s in this process: %s\n",
				len(silent), store.RequestRole, strings.Join(silent, ", "))
		}
		return true
	}
	began := time.Now()
	report, err := judgeProcessStatements(statements, bound)
	if err == nil && report.tooOld {
		fmt.Fprintf(w, "storetest: the request index check judges none of the %d statements sent as %s: PostgreSQL %s is older than 18.7 and keeps index searches that production loses\n",
			len(statements), store.RequestRole, report.server)
		return true
	}
	var faults []IndexFault
	if err == nil {
		faults, err = withoutExceptions(report.faults, indexExceptions)
	}
	if err == nil {
		faults, err = withoutClosedOnPurpose(faults, closedOnPurpose)
	}
	if err != nil {
		fmt.Fprintf(w, "storetest: FAIL: the request index check could not judge the %d statements sent as %s: %v\n", len(statements), store.RequestRole, err)
		return false
	}
	fmt.Fprintf(w, "storetest: request index check: %d statements sent as %s, %d of them skipped, %d faults and %d excepted, %d sent by tests alone, in %s on PostgreSQL %s\n",
		len(statements), store.RequestRole, report.skips(), len(faults), len(report.faults)-len(faults), testsOnly, time.Since(began).Round(time.Millisecond), report.server)
	for _, control := range report.notApplicable {
		fmt.Fprintf(w, "storetest: %s\n", control)
	}
	for _, line := range report.oneRow.lines() {
		fmt.Fprintf(w, "storetest: %s\n", line)
	}
	for _, skipped := range report.skipped {
		fmt.Fprintf(w, "storetest: %s\n", skipped)
	}
	for _, fault := range faults {
		fmt.Fprintf(w, "storetest: FAIL: %s\n", fault)
	}
	fmt.Fprintf(w, "storetest: the request index check does not see what runs inside a trigger, inside a function that only a policy or a view calls, in a server process that a test started, or inside these functions, which run with their caller's rights: %s\n",
		namesOrNone(report.unseen))
	if silent := silentRoutes(); len(silent) > 0 {
		fmt.Fprintf(w, "storetest: the request index check says nothing of the %d mounted routes that sent no statement as %s in this process: %s\n",
			len(silent), store.RequestRole, strings.Join(silent, ", "))
	}
	return len(faults) == 0
}

func judgeProcessStatements(statements []requestStatement, bound time.Time) (indexReport, error) {
	raw, _, err := serverFromEnv()
	if err != nil {
		return indexReport{}, err
	}
	shared.once.Do(func() { shared.err = openAdmin(raw, bound, true) })
	if shared.err != nil {
		return indexReport{}, fmt.Errorf("open the admin pool: %w", shared.err)
	}
	ctx, cancel := context.WithDeadline(context.Background(), bound)
	defer cancel()
	var report indexReport
	if err := shared.admin.QueryRow(ctx, `select current_setting('server_version'), current_setting('server_version_num')::int < $1`,
		firstJudgedServer).Scan(&report.server, &report.tooOld); err != nil {
		return indexReport{}, fmt.Errorf("read the server's version: %w", err)
	}
	if report.tooOld {
		return report, nil
	}
	return judgeRequestStatements(ctx, statements, bound, true)
}

func judgeRequestStatements(ctx context.Context, statements []requestStatement, end time.Time, bounded bool) (indexReport, error) {
	template, err := makeOpen(end, bounded)
	if err != nil {
		return indexReport{}, fmt.Errorf("prepare Open's template: %w", err)
	}
	name, err := runDatabaseName(testDatabasePrefix)
	if err != nil {
		return indexReport{}, err
	}
	again := func() (string, error) { return resolveOpenTiming(end, bounded, false) }
	if _, err := createFrom(template, again, func(from string) error {
		return adminExecUntil(end, bounded, cloneStatement(name, from), nil)
	}); err != nil {
		return indexReport{}, fmt.Errorf("clone Open's template: %w", err)
	}
	defer dropDatabase(name)
	if err := productionSettings(end, bounded, name, "the request index check's database", nil); err != nil {
		return indexReport{}, err
	}
	connect, err := testdb.WithConnectEnd(databaseURL(shared.server, name), end, bounded)
	if err != nil {
		return indexReport{}, err
	}
	config, err := store.ConnConfig(connect)
	if err != nil {
		return indexReport{}, err
	}
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return indexReport{}, fmt.Errorf("connect to the request index check's database: %w", err)
	}
	defer closeWithin(conn)
	return checkStatements(ctx, conn, statements)
}

func checkStatements(ctx context.Context, conn *pgx.Conn, statements []requestStatement) (indexReport, error) {
	tx, err := conn.Begin(ctx)
	if err != nil {
		return indexReport{}, fmt.Errorf("begin the check's transaction: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	catalog, err := prepareTables(ctx, tx)
	if err != nil {
		return indexReport{}, err
	}
	_, notApplicable, err := proveControls(ctx, tx, catalog)
	if err != nil {
		return indexReport{}, err
	}
	report, err := judgeStatements(ctx, tx, statements, catalog)
	report.server, report.notApplicable = conn.PgConn().ParameterStatus("server_version"), notApplicable
	return report, err
}

func closedRefusal(owner, request statementSearches, catalog checkCatalog) bool {
	if owner.refused != nil || request.refused == nil || !store.ReadSQLState(request.refused).Is(pgerrcode.InsufficientPrivilege) {
		return false
	}
	for table := range owner.tables {
		if slices.Contains(catalog.closedRevoked, table) {
			return true
		}
	}
	return false
}

func judgeStatements(ctx context.Context, tx pgx.Tx, statements []requestStatement, catalog checkCatalog) (indexReport, error) {
	if _, err := tx.Exec(ctx, "set local role none"); err != nil {
		return indexReport{}, fmt.Errorf("become the tables' owner: %w", err)
	}
	owner, err := searchesOf(ctx, tx, statements, catalog.partial)
	if err != nil {
		return indexReport{}, fmt.Errorf("plan the statements as the owner: %w", err)
	}
	if _, err := tx.Exec(ctx, "set local role "+store.RequestRole); err != nil {
		return indexReport{}, fmt.Errorf("become %s: %w", store.RequestRole, err)
	}
	if err := store.SetViewer(ctx, tx, store.Viewer{Open: true, Sees: catalog.projects}); err != nil {
		return indexReport{}, fmt.Errorf("give the plans a viewer: %w", err)
	}
	request, err := searchesOf(ctx, tx, statements, catalog.partial)
	if err != nil {
		return indexReport{}, fmt.Errorf("plan the statements as %s: %w", store.RequestRole, err)
	}

	report := indexReport{oneRow: oneRowReads{}}
	found := faultList{}
	for index, statement := range statements {
		if owner[index].skipped != "" {
			report.skip(statement, owner[index].skipped)
			continue
		}
		functions, unread := catalog.calledIn(statement.sql)
		if unread != nil {
			found.add(statement, IndexFault{Refused: unread})
		}
		report.unseen = append(report.unseen, functions...)
		if closedRefusal(owner[index], request[index], catalog) {
			for table := range owner[index].tables {
				if slices.Contains(catalog.closed, table) {
					found.add(statement, IndexFault{Table: table, Closed: true})
				}
			}
			continue
		}
		if refused := planRefusal(owner[index].refused, request[index].refused); refused != nil {
			found.add(statement, IndexFault{Refused: refused})
			continue
		}
		comparePlans(statement, owner[index], request[index], catalog, found, report.oneRow)
	}
	slices.Sort(report.unseen)
	report.unseen = slices.Compact(report.unseen)
	report.faults = found.sorted()
	return report, nil
}

func planRefusal(owner, request error) error {
	if owner != nil {
		return fmt.Errorf("Postgres has no plan for it as the owner: %w", owner)
	}
	if request != nil {
		return fmt.Errorf("Postgres has no plan for it as %s: %w", store.RequestRole, request)
	}
	return nil
}

func comparePlans(statement requestStatement, owner, request statementSearches, catalog checkCatalog, found faultList, oneRow oneRowReads) {
	for table := range owner.tables {
		if slices.Contains(catalog.closed, table) {
			found.add(statement, IndexFault{Table: table, Closed: true})
		}
	}
	for mode, bitmaps := range bitmapScans {
		tables := map[string][]indexSearch{}
		maps.Copy(tables, owner.byTable[mode])
		maps.Copy(tables, request.byTable[mode])
		for table := range tables {
			rows, known := catalog.protected[table]
			if !known || slices.Contains(catalog.closed, table) {
				continue
			}
			if rows.refused != nil {
				found.add(statement, IndexFault{Table: table, Refused: rows.refused})
				continue
			}
			if rows.oneRow != "" {
				oneRow.add(table, rows, statement)
				continue
			}
			wanted, searches := owner.byTable[mode][table], request.byTable[mode][table]
			whole, lost := lostSearches(wanted, searches)
			if whole {
				found.add(statement, IndexFault{Table: table, Whole: true, Bitmaps: []string{bitmaps}})
			}
			for _, columns := range lost {
				found.add(statement, IndexFault{Table: table, Without: columns, Bitmaps: []string{bitmaps}})
			}
			if !whole && len(lost) == 0 && len(searches) < len(wanted) {
				found.add(statement, IndexFault{Table: table, Check: true, Bitmaps: []string{bitmaps}})
			}
		}
	}
}

type heldFault struct {
	IndexFault
	sent map[string]bool
}

type faultList map[string]*heldFault

func (l faultList) add(statement requestStatement, fault IndexFault) {
	about := statement.sql
	switch {
	case fault.Refused != nil && fault.Table != "":
		about = fault.Refused.Error()
	case fault.Refused != nil:
		about += "\x00" + fault.Refused.Error()
	}
	key := strings.Join([]string{fault.Table, strings.Join(fault.Without, ","), fmt.Sprint(fault.Whole, fault.Check, fault.Closed), about}, "\x00")
	held := l[key]
	if held == nil {
		fault.Place, fault.SQL = statement.place, statement.sql
		held = &heldFault{IndexFault: fault, sent: map[string]bool{}}
		l[key] = held
	}
	held.sent[statement.sql] = true
	for _, bitmaps := range fault.Bitmaps {
		if !slices.Contains(held.Bitmaps, bitmaps) {
			held.Bitmaps = append(held.Bitmaps, bitmaps)
		}
	}
}

func (l faultList) sorted() []IndexFault {
	var faults []IndexFault
	for _, key := range slices.Sorted(maps.Keys(l)) {
		fault := l[key].IndexFault
		fault.Statements = len(l[key].sent)
		faults = append(faults, fault)
	}
	return faults
}

func lostSearches(owner, request []indexSearch) (whole bool, lost [][]string) {
	servedBy := make([]int, len(request))
	for candidate := range servedBy {
		servedBy[candidate] = -1
	}
	var serve func(wanted int, tried []bool) bool
	serve = func(wanted int, tried []bool) bool {
		for candidate, search := range request {
			if tried[candidate] || len(missingFrom(search.columns, owner[wanted].columns)) > 0 {
				continue
			}
			tried[candidate] = true
			if servedBy[candidate] < 0 || serve(servedBy[candidate], tried) {
				servedBy[candidate] = wanted
				return true
			}
		}
		return false
	}
	var unserved, weaker [][]string
	withoutColumns := 0
	for wanted, search := range owner {
		if len(search.columns) == 0 {
			withoutColumns++
		} else if !serve(wanted, make([]bool, len(request))) {
			unserved = append(unserved, search.columns)
		}
	}
	for candidate, search := range request {
		switch {
		case servedBy[candidate] >= 0:
		case len(search.columns) == 0 && withoutColumns > 0:
			withoutColumns--
		default:
			weaker = append(weaker, search.columns)
		}
	}
	for len(unserved) > 0 && len(weaker) > 0 {
		wanted, by, nearest := 0, 0, missingFrom(weaker[0], unserved[0])
		for i := range unserved {
			for j := range weaker {
				if missing := missingFrom(weaker[j], unserved[i]); len(missing) < len(nearest) {
					wanted, by, nearest = i, j, missing
				}
			}
		}
		lost = append(lost, nearest)
		unserved = slices.Delete(unserved, wanted, wanted+1)
		weaker = slices.Delete(weaker, by, by+1)
	}
	return wholeReads(request) > wholeReads(owner), lost
}

func wholeReads(searches []indexSearch) int {
	whole := 0
	for _, search := range searches {
		if search.whole {
			whole++
		}
	}
	return whole
}

func missingFrom(searched, wanted []string) []string {
	return slices.DeleteFunc(slices.Clone(wanted), func(column string) bool { return slices.Contains(searched, column) })
}
