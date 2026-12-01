package store_test

//ci:builds packages/envoy/internal/dispatch/store . TestRowSecurityAnswersTheVisibilityRuleOnEveryReadPath runs go list -deps -export over the imports of the package's non-test source

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// rsSeedsEnv names the seeds of a deep run: a comma-separated list of seeds, or "fresh:<n>" for n
// seeds drawn from the clock, each printed so that a failure can be run again with it. Unset, the
// run takes rsFixedSeeds, which CI runs.
const rsSeedsEnv = "ROW_SECURITY_SEEDS"

// rsGeneratorEnv set to "empty" makes the generator write no world at all, which the run must
// answer UNKNOWN rather than pass (INFRA-7193 R3).
const rsGeneratorEnv = "ROW_SECURITY_GENERATOR"

// rsFixedSeeds are CI's seeds: seed 4 makes a world with no private project (R6), the others
// worlds with private ones.
var rsFixedSeeds = []uint64{1, 2, 3, 4, 5, 6}

// rsStatement is one statement the run reads with: a list of a table, a search, or a graph read.
// Each answers one text per row, the row's identity, which the recorded owners judge: a row of
// table, or for a graph read (table empty) an edge, by the projects of the objects at its ends.
type rsStatement struct {
	name  string
	kind  string
	table string
	sql   string
	args  []any
}

// rsFinding is one read of the request role that differs from the expected answer.
type rsFinding struct {
	seed      uint64
	caller    string
	path      string
	statement string
	row       string
	owners    []string
	want, got bool
	detail    string
}

func (f rsFinding) String() string {
	if f.detail != "" {
		return fmt.Sprintf("seed %d, %s, %s, %s: %s", f.seed, f.caller, f.path, f.statement, f.detail)
	}
	verb := "reads a row the rule hides"
	if f.want {
		verb = "does not read a row the rule admits"
	}
	return fmt.Sprintf("seed %d, %s, %s, %s %s: row %q of projects %q", f.seed, f.caller, f.path, f.statement, verb, f.row, f.owners)
}

// rsPathCount is how many calls one read path ran and how many rows they returned.
type rsPathCount struct{ calls, rows int }

// rsTally is what a run read, over every world: the calls and rows of each read path, the rows
// recorded and read in each class, the rows recorded in each secured table, and the worlds,
// callers and comparisons.
type rsTally struct {
	mu          sync.Mutex
	paths       map[string]*rsPathCount
	classTables map[store.RowSecurityClass]map[string]bool
	classRows   map[store.RowSecurityClass]int
	tableRows   map[string]int
	refusedX    map[string]bool
	worlds      int
	callers     int
	rows        int
	compared    int
}

func newRSTally() *rsTally {
	return &rsTally{paths: map[string]*rsPathCount{}, classTables: map[store.RowSecurityClass]map[string]bool{},
		classRows: map[store.RowSecurityClass]int{}, tableRows: map[string]int{}, refusedX: map[string]bool{}}
}

// call counts one call of each of paths that returned rows rows.
func (t *rsTally) call(rows int, paths ...string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for _, path := range paths {
		count := t.paths[path]
		if count == nil {
			count = &rsPathCount{}
			t.paths[path] = count
		}
		count.calls++
		count.rows += rows
	}
}

// rsRun is one world's run: its database, its record, its statements and their owner reads, and
// the findings.
type rsRun struct {
	t          *testing.T
	ctx        context.Context
	world      *rsWorld
	system     *store.Store
	request    *store.Pool
	tables     []rsTable
	record     *rsRecord
	statements []rsStatement
	owner      map[string]map[string]bool
	baseline   map[string]map[string]bool
	tally      *rsTally
	mu         sync.Mutex
	findings   []rsFinding
	unknown    []string
}

// TestRowSecurityAnswersTheVisibilityRuleOnEveryReadPath is INFRA-7193's differential run (R1):
// for every generated world, every caller of it and every read path of package store that runs as
// the request role, the rows the request role reads equal the rows the visibility rule of
// INFRA-3862's R2 (rsWorld.admits, written in this test) admits among the table owner's read of the
// same statement, the rule applied to each row's projects as the generator recorded them when it
// wrote the row. It prints each read path with its calls and rows, and each class of
// store.RowSecurityClasses with its tables and rows, and fails for a read path of the store's
// list (rsReadPaths) that ran no call or returned no row, a class that held no row, and a run that
// read nothing (UNKNOWN).
func TestRowSecurityAnswersTheVisibilityRuleOnEveryReadPath(t *testing.T) {
	t.Parallel()
	api := rsStoreAPIOf(t, ".")
	if refusals := rsPathRefusals(api); len(refusals) > 0 {
		t.Fatalf("the read paths of package store are not all classed:\n%s", strings.Join(refusals, "\n"))
	}
	seeds := rsSeeds(t)
	tally := newRSTally()
	var findings []rsFinding
	var unknown []string
	var mu sync.Mutex
	t.Run("worlds", func(t *testing.T) {
		for _, seed := range seeds {
			t.Run(fmt.Sprintf("seed=%d", seed), func(t *testing.T) {
				t.Parallel()
				world := newRSWorld(seed)
				if os.Getenv(rsGeneratorEnv) == "empty" {
					world = &rsWorld{seed: seed}
				}
				run := newRSRun(t, world, store.OpenMigratedForTest(t), tally)
				run.readAll(rsReaders)
				mu.Lock()
				defer mu.Unlock()
				findings = append(findings, run.findings...)
				unknown = append(unknown, run.unknown...)
			})
		}
	})
	t.Log(tally.report())
	if problems := rsCoverageRefusals(tally, rsReadPaths); len(problems) > 0 {
		unknown = append(unknown, problems...)
	}
	if len(unknown) > 0 {
		t.Errorf("UNKNOWN: the run could not judge what it was to read:\n%s", strings.Join(unknown, "\n"))
	}
	for _, finding := range findings {
		t.Errorf("%s", finding)
	}
}

// rsSeeds is the seeds of the run: rsSeedsEnv's, else rsFixedSeeds.
func rsSeeds(t *testing.T) []uint64 {
	t.Helper()
	raw := strings.TrimSpace(os.Getenv(rsSeedsEnv))
	if raw == "" {
		return rsFixedSeeds
	}
	if fresh, ok := strings.CutPrefix(raw, "fresh:"); ok {
		n, err := strconv.Atoi(fresh)
		if err != nil || n < 1 {
			t.Fatalf("%s=%q: fresh:<n> takes a count of 1 or more", rsSeedsEnv, raw)
		}
		var seeds []uint64
		for range n {
			seed := uint64(time.Now().UnixNano()) ^ uint64(len(seeds))<<48
			seeds = append(seeds, seed)
		}
		t.Logf("%s: fresh seeds %v", rsSeedsEnv, seeds)
		return seeds
	}
	var seeds []uint64
	for field := range strings.SplitSeq(raw, ",") {
		seed, err := strconv.ParseUint(strings.TrimSpace(field), 10, 64)
		if err != nil {
			t.Fatalf("%s=%q: %q is no seed", rsSeedsEnv, raw, field)
		}
		seeds = append(seeds, seed)
	}
	return seeds
}

// newRSRun writes world into database, opens the request pool beside it and reads each statement
// as the owner.
func newRSRun(t *testing.T, world *rsWorld, database *store.Store, tally *rsTally) *rsRun {
	t.Helper()
	ctx := context.Background()
	request, err := store.OpenRequestPoolForTest(ctx, database.Pool)
	if err != nil {
		t.Fatalf("open the request pool: %v", err)
	}
	tables := rsTables(t, ctx, database)
	run := &rsRun{t: t, ctx: ctx, world: world, system: database, request: request, tables: tables, tally: tally}
	graphBaseline := run.ownerRead(rsGraphStatements())
	run.record = rsWrite(t, ctx, database, world, tables)
	run.statements = rsStatementsOf(tables)
	run.owner = run.ownerRead(run.statements)
	run.baseline = map[string]map[string]bool{}
	for _, statement := range run.statements {
		if statement.table != "" {
			run.baseline[statement.name] = run.record.baseline[statement.table]
		} else {
			run.baseline[statement.name] = graphBaseline[statement.name]
		}
	}
	tally.mu.Lock()
	if len(world.projects) > 0 {
		tally.worlds++
	}
	tally.callers += len(world.callers)
	for _, table := range tables {
		if table.secured {
			tally.tableRows[table.name] += run.record.rows(table.name)
		}
		if rows := run.record.rows(table.name); rows > 0 {
			if tally.classTables[table.class] == nil {
				tally.classTables[table.class] = map[string]bool{}
			}
			tally.classTables[table.class][table.name] = true
			tally.classRows[table.class] += rows
			tally.rows += rows
		}
	}
	tally.mu.Unlock()
	return run
}

// rsStatementsOf is every statement the run reads with: a list of each secured table, a search of
// each secured table that holds a search column, the asks outside asks_anchor_artifact_id
// ((*Store).AsksOutsideAnchorArtifactIndex's rows), the keyword relation at a cut after every
// row (TextVersions.SQL), and the graph reads.
func rsStatementsOf(tables []rsTable) []rsStatement {
	var statements []rsStatement
	for _, table := range tables {
		if !table.secured {
			continue
		}
		from := "public." + pgx.Identifier{table.name}.Sanitize()
		statements = append(statements, rsStatement{name: "list " + table.name, kind: "list", table: table.name, sql: "select " + table.identity + " from " + from})
		if slices.Contains(rsSearchTables, table.name) {
			statements = append(statements, rsStatement{name: "search " + table.name, kind: "search", table: table.name,
				sql: "select " + table.identity + " from " + from + " where search @@ plainto_tsquery('english', $1)", args: []any{rsWord}})
		}
		switch table.name {
		case "asks":
			statements = append(statements, rsStatement{name: "asks outside asks_anchor_artifact_id", kind: "list", table: "asks",
				sql: "select " + table.identity + " from public.asks where anchor is not null and anchor->>'artifact_id' is not null and " + store.CanonicalUUID(`anchor->>'artifact_id'`) + " is null"})
		case "search_text_versions":
			relation := store.TextVersions{Cut: rsFarCut}.SQL()
			statements = append(statements, rsStatement{name: "the keyword relation (TextVersions.SQL)", kind: "search", table: table.name,
				sql: "select " + strings.ReplaceAll(table.identity, `coalesce("`, `coalesce(v."`) + " from " + relation + " v"})
		case "embeddings":
			statements = append(statements, rsStatement{name: "vector search embeddings", kind: "search", table: table.name,
				sql: "select " + table.identity + " from public.embeddings where embedding is not null order by embedding <=> array_fill(0.5::real, array[1536])::vector limit 1000"})
		case "repo_projects":
			statements = append(statements, rsStatement{name: "the rename pairs of repo_projects", kind: "list", table: table.name,
				sql: "select " + table.identity + " from public.repo_projects where renamed_to is not null and lower(repo) <> lower(renamed_to)"})
		}
	}
	return append(statements, rsGraphStatements()...)
}

// rsSearchTables are the secured tables whose rows carry a tsvector named search, which the
// keyword search reads.
var rsSearchTables = []string{"issues", "comments", "asks", "messages", "artifact_versions", "document_search", "search_text_versions"}

// rsFarCut is a cut after every row the generator writes.
var rsFarCut = time.Date(2100, 1, 1, 0, 0, 0, 0, time.UTC)

// rsGraphStatements are the graph reads: each edge of the graph views, named by its ends and its
// kind, which the projects of the objects at its ends judge.
func rsGraphStatements() []rsStatement {
	var statements []rsStatement
	for _, view := range []string{"graph_edges", "graph_edge_links"} {
		statements = append(statements, rsStatement{name: "graph read " + view, kind: "graph",
			sql: "select from_kind || ' ' || from_id || ' | ' || kind || ' | ' || to_kind || ' ' || to_id from public." + view})
	}
	return statements
}

// ownerRead reads each statement on the system pool, as the table owner, and answers each one's
// identities by the statement's name.
func (r *rsRun) ownerRead(statements []rsStatement) map[string]map[string]bool {
	r.t.Helper()
	read := map[string]map[string]bool{}
	for _, statement := range statements {
		rows, err := r.system.Pool.Query(r.ctx, statement.sql, statement.args...)
		if err != nil {
			r.t.Fatalf("read %s as the owner: %v", statement.name, err)
		}
		identities, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			r.t.Fatalf("read %s as the owner: %v", statement.name, err)
		}
		read[statement.name] = map[string]bool{}
		for _, identity := range identities {
			read[statement.name][identity] = true
		}
	}
	return read
}

// ownersOfRow is the recorded projects of one row a statement answered: the row's own record for
// a statement of a table, the projects of the objects at both ends for a graph read. ok is false
// where the generator recorded no such row or object.
func (r *rsRun) ownersOfRow(statement rsStatement, identity string) ([]string, bool) {
	if statement.table != "" {
		return r.record.ownersOf(statement.table, identity)
	}
	parts := strings.Split(identity, " | ")
	if len(parts) != 3 {
		return nil, false
	}
	from, fromOK := r.record.objects[parts[0]]
	to, toOK := r.record.objects[parts[2]]
	if !fromOK || !toOK {
		return nil, false
	}
	return append(slices.Clone(from), to...), true
}

// expected is what caller must read of statement: each row of the owner's read that the baseline
// did not hold and the rule admits (every row, for an owner path). A row the generator recorded
// nothing of is an UNKNOWN, once per statement.
func (r *rsRun) expected(caller rsCaller, statement rsStatement, ownerPath bool) map[string]bool {
	want := map[string]bool{}
	for identity := range r.owner[statement.name] {
		if r.baseline[statement.name][identity] {
			continue
		}
		owners, ok := r.ownersOfRow(statement, identity)
		if !ok {
			r.noteUnknown(fmt.Sprintf("seed %d: %s answers the row %q as the owner, which the generator recorded no projects of", r.world.seed, statement.name, identity))
			continue
		}
		if ownerPath || r.world.admits(caller, owners) {
			want[identity] = true
		}
	}
	return want
}

// noteUnknown records an UNKNOWN once.
func (r *rsRun) noteUnknown(line string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !slices.Contains(r.unknown, line) {
		r.unknown = append(r.unknown, line)
	}
}

// compare records a finding for each row in which got, what caller read of statement through
// path, differs from the expected answer, the baseline's rows left out of both.
func (r *rsRun) compare(caller rsCaller, path string, statement rsStatement, got []string) {
	ownerPath := slices.Contains(rsOwnerPaths, path)
	want := r.expected(caller, statement, ownerPath)
	read := map[string]bool{}
	for _, identity := range got {
		if !r.baseline[statement.name][identity] {
			read[identity] = true
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.tally.mu.Lock()
	r.tally.compared += len(r.owner[statement.name])
	r.tally.mu.Unlock()
	for identity := range read {
		if !want[identity] {
			owners, _ := r.ownersOfRow(statement, identity)
			r.findings = append(r.findings, rsFinding{seed: r.world.seed, caller: caller.name, path: path, statement: statement.name, row: identity, owners: owners, want: false, got: true})
		}
	}
	for identity := range want {
		if !read[identity] {
			owners, _ := r.ownersOfRow(statement, identity)
			r.findings = append(r.findings, rsFinding{seed: r.world.seed, caller: caller.name, path: path, statement: statement.name, row: identity, owners: owners, want: true, got: false})
		}
	}
}

// compareCount records a finding where n, the count caller read of statement through path,
// differs from the expected answer's.
func (r *rsRun) compareCount(caller rsCaller, path string, statement rsStatement, n int64) {
	want := int64(len(r.expected(caller, statement, slices.Contains(rsOwnerPaths, path))))
	if n == want {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.findings = append(r.findings, rsFinding{seed: r.world.seed, caller: caller.name, path: path, statement: statement.name,
		detail: fmt.Sprintf("counts %d rows, and the rule admits %d", n, want)})
}

// fail records an error a read path answered where it should have read.
func (r *rsRun) fail(caller rsCaller, path, statement string, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.findings = append(r.findings, rsFinding{seed: r.world.seed, caller: caller.name, path: path, statement: statement, detail: "fails: " + err.Error()})
}

// rsCallersAtOnce is how many callers of one world read at once: each reads on the request pool,
// which holds no more connections than the system pool beside it.
const rsCallersAtOnce = 4

// readAll runs readers under every caller of the world, rsCallersAtOnce callers at once, and the
// checks of the tables of classes N and X.
func (r *rsRun) readAll(readers []rsReader) {
	r.t.Helper()
	slots := make(chan struct{}, rsCallersAtOnce)
	var callers sync.WaitGroup
	for index, caller := range r.world.callers {
		viewer, err := access.Resolve(r.ctx, r.system.Pool, caller.actor)
		if err != nil {
			r.t.Fatalf("seed %d: resolve %s: %v", r.world.seed, caller.name, err)
		}
		viewer.Credential = model.CallerCredentialOf(caller.actor)
		ctx := store.WithViewer(store.WithTransactionTracking(r.ctx), viewer)
		slots <- struct{}{}
		callers.Go(func() {
			defer func() { <-slots }()
			for _, reader := range readers {
				reader(r, ctx, caller, index)
			}
			r.readUnsecured(ctx, caller)
		})
	}
	callers.Wait()
}

// listStatements are the run's statements of one table each, lists and searches alike.
func (r *rsRun) tableStatements() []rsStatement {
	var statements []rsStatement
	for _, statement := range r.statements {
		if statement.table != "" {
			statements = append(statements, statement)
		}
	}
	return statements
}

// collect reads every row of rows as one text column.
func collect(rows pgx.Rows, err error) ([]string, error) {
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// baselineOf is the baseline identities of table, as an argument a statement can bind.
func (r *rsRun) baselineOf(table string) []string {
	identities := make([]string, 0, len(r.record.baseline[table]))
	for identity := range r.record.baseline[table] {
		identities = append(identities, identity)
	}
	slices.Sort(identities)
	return identities
}

// countStatement and execStatement count the rows of table that the baseline did not hold.
func countStatement(table rsTable) string {
	return "select count(*) from public." + pgx.Identifier{table.name}.Sanitize() + " where " + table.identity + " <> all($1::text[])"
}

func execStatement(table rsTable) string {
	return "select 1 from public." + pgx.Identifier{table.name}.Sanitize() + " where " + table.identity + " <> all($1::text[])"
}

// listOf is the list statement of table, which rsStatementsOf makes for every secured table.
func (r *rsRun) listOf(table string) rsStatement {
	for _, statement := range r.statements {
		if statement.name == "list "+table {
			return statement
		}
	}
	panic("rsStatementsOf made no list statement of " + table)
}

// samples is one row the rule admits to caller and one it hides, of table's list, the first of
// each in order, which the gets read one at a time.
func (r *rsRun) samples(caller rsCaller, table string) []string {
	list := r.listOf(table)
	want := r.expected(caller, list, false)
	var admitted, hidden []string
	for identity := range r.owner[list.name] {
		if r.baseline[list.name][identity] {
			continue
		}
		if want[identity] {
			admitted = append(admitted, identity)
		} else {
			hidden = append(hidden, identity)
		}
	}
	slices.Sort(admitted)
	slices.Sort(hidden)
	return append(admitted[:min(1, len(admitted))], hidden[:min(1, len(hidden))]...)
}

// securedTables is the world's secured tables.
func (r *rsRun) securedTables() []rsTable {
	var tables []rsTable
	for _, table := range r.tables {
		if table.secured {
			tables = append(tables, table)
		}
	}
	return tables
}

// readUnsecured holds the tables of class N and X: a table of class N has row security off, so the
// request role reads every row the owner reads; a table of class X refuses the request role
// (SQLSTATE 42501), since the role migration revokes its privileges.
func (r *rsRun) readUnsecured(ctx context.Context, caller rsCaller) {
	for _, table := range r.tables {
		if table.secured {
			continue
		}
		statement := "select " + table.identity + " from public." + pgx.Identifier{table.name}.Sanitize()
		got, err := collect(r.request.Query(ctx, statement))
		switch table.class {
		case store.RowSecurityNoPrivilege:
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && pgErr.Code == "42501" {
				r.tally.mu.Lock()
				r.tally.refusedX[table.name] = true
				r.tally.mu.Unlock()
				continue
			}
			r.fail(caller, "(*Pool).Query", "list "+table.name, fmt.Errorf("the request role read %s (%v), a table of class X it holds no privilege on", table.name, err))
		default:
			if err != nil {
				r.fail(caller, "(*Pool).Query", "list "+table.name, err)
				continue
			}
			owner, err := collect(r.system.Pool.Query(r.ctx, statement))
			if err != nil {
				r.fail(caller, "the owner's read", "list "+table.name, err)
				continue
			}
			slices.Sort(got)
			slices.Sort(owner)
			if !slices.Equal(got, owner) {
				r.fail(caller, "(*Pool).Query", "list "+table.name, fmt.Errorf("the request role read %d rows of %s, a table of class N with row security off, and the owner %d", len(got), table.name, len(owner)))
			}
			if len(owner) > 0 {
				r.tally.mu.Lock()
				if r.tally.classTables[table.class] == nil {
					r.tally.classTables[table.class] = map[string]bool{}
				}
				if !r.tally.classTables[table.class][table.name] {
					r.tally.classRows[table.class] += len(owner)
				}
				r.tally.classTables[table.class][table.name] = true
				r.tally.mu.Unlock()
			}
		}
	}
}

// report is the run's tally in lines: each read path with its calls and rows, each class with its
// tables and rows, and the totals.
func (t *rsTally) report() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "row security differential run: %d worlds, %d callers, %d recorded rows, %d owner rows compared\n", t.worlds, t.callers, t.rows, t.compared)
	b.WriteString("read paths (calls, rows returned to the request role):\n")
	for _, path := range rsReadPaths {
		count := t.paths[path]
		if count == nil {
			count = &rsPathCount{}
		}
		fmt.Fprintf(&b, "  %-42s calls %6d  rows %8d\n", path, count.calls, count.rows)
	}
	classes := rsClasses()
	held := 0
	for _, rows := range t.tableRows {
		if rows > 0 {
			held++
		}
	}
	fmt.Fprintf(&b, "secured tables holding generated rows: %d of %d\n", held, len(t.tableRows))
	fmt.Fprintf(&b, "table classes (%d of store.RowSecurityClasses):\n", len(classes))
	for _, class := range classes {
		switch class {
		case store.RowSecurityNoPrivilege:
			fmt.Fprintf(&b, "  %-7s tables refused to the request role: %d\n", class, len(t.refusedX))
		default:
			fmt.Fprintf(&b, "  %-7s tables with rows %3d  recorded rows %6d\n", class, len(t.classTables[class]), t.classRows[class])
		}
	}
	return b.String()
}

// rsClasses is every class store.RowSecurityClasses names, sorted.
func rsClasses() []store.RowSecurityClass {
	var classes []store.RowSecurityClass
	for _, table := range store.RowSecurityClasses {
		if !slices.Contains(classes, table.Class) {
			classes = append(classes, table.Class)
		}
	}
	slices.Sort(classes)
	return classes
}

// rsCoverageRefusals is each way the run read too little to judge, the UNKNOWN lines: no world,
// no caller, no recorded row, a read path of paths that ran no call or returned no row, and a class
// of store.RowSecurityClasses that held no row (or, for class X, no table the request role was
// refused).
func rsCoverageRefusals(tally *rsTally, paths []string) []string {
	tally.mu.Lock()
	defer tally.mu.Unlock()
	var refusals []string
	if tally.worlds == 0 {
		refusals = append(refusals, "the generator made no world with a project")
	}
	if tally.callers == 0 {
		refusals = append(refusals, "the generator made no caller")
	}
	if tally.rows == 0 {
		refusals = append(refusals, "the generator recorded no row")
	}
	for _, path := range paths {
		count := tally.paths[path]
		switch {
		case count == nil || count.calls == 0:
			refusals = append(refusals, fmt.Sprintf("the read path %s ran no call", path))
		case count.rows == 0:
			refusals = append(refusals, fmt.Sprintf("the read path %s returned no row in any world", path))
		}
	}
	for _, class := range rsClasses() {
		switch class {
		case store.RowSecurityNoPrivilege:
			if len(tally.refusedX) == 0 {
				refusals = append(refusals, fmt.Sprintf("no table of class %s was read, so none was seen refused", class))
			}
		default:
			if len(tally.classTables[class]) == 0 {
				refusals = append(refusals, fmt.Sprintf("no table of class %s held a row", class))
			}
		}
	}
	if tally.worlds > 0 {
		for _, table := range slices.Sorted(maps.Keys(tally.tableRows)) {
			if tally.tableRows[table] == 0 {
				refusals = append(refusals, fmt.Sprintf("the secured table %s held no row the generator wrote: write one in rsProjectRows", table))
			}
		}
	}
	return refusals
}
