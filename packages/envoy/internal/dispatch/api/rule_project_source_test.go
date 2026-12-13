//go:build !race

package api

//ci:reads packages/envoy/**/*.go `packages/envoy/internal/dispatch/sourcetest/source.go#ScanModuleSources` and `packages/envoy/internal/dispatch/sourcetest/sql.go#TestSources` read production statements and fixture writers for these inventories
//ci:reads packages/envoy/**/*.sql `packages/envoy/internal/dispatch/sourcetest/sql.go#SQLFiles` reads statements outside Go, including migrations where a rule names them

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"iter"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	pg "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/sourcetest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type projectSourceFacts struct {
	sources   []sourcetest.Source
	constants map[string]string
}

var projectSources = sync.OnceValues(func() (*projectSourceFacts, error) {
	sources, err := sourcetest.CachedModuleSources()
	if err != nil {
		return nil, err
	}
	constants, err := sourcetest.StringConstants(sources)
	return &projectSourceFacts{sources: sources, constants: constants}, err
})

func sourceFacts(t *testing.T) *projectSourceFacts {
	t.Helper()
	f, err := projectSources()
	if err != nil {
		t.Fatal(err)
	}
	return f
}
func ruleProjectPath(path string) string {
	return strings.TrimPrefix(filepath.ToSlash(path), sourcetest.ModuleRoot+"/")
}
func projectStatements(t *testing.T, migrations bool) iter.Seq[sourcetest.Statement] {
	t.Helper()
	return func(yield func(sourcetest.Statement) bool) {
		f := sourceFacts(t)
		for _, source := range f.sources {
			for _, statement := range sourcetest.GoStatements([]sourcetest.Source{source}, f.constants) {
				statement.Path = ruleProjectPath(statement.Path)
				if !yield(statement) {
					return
				}
			}
		}
		for _, statement := range sourcetest.SQLFiles(t, sourcetest.ModuleRoot, migrations) {
			statement.Path = ruleProjectPath(statement.Path)
			if !yield(statement) {
				return
			}
		}
	}
}
func projectControls(t *testing.T) []sourcetest.Statement {
	t.Helper()
	s := parseRuleProjectFixture(t, "source_controls.go.txt")
	constants, err := sourcetest.StringConstants([]sourcetest.Source{s})
	if err != nil {
		t.Fatal(err)
	}
	return sourcetest.GoStatements([]sourcetest.Source{s}, constants)
}
func projectControl(t *testing.T, name string, judge func(sourcetest.Statement) []string) {
	t.Helper()
	found := false
	for _, s := range projectControls(t) {
		if s.Function == name {
			found = true
			sourcetest.RequireControl(t, name, judge(s))
		}
	}
	if !found {
		t.Fatalf("no negative control named %s", name)
	}
}
func reportProjectProblems(t *testing.T, problems []string) {
	t.Helper()
	slices.Sort(problems)
	for _, problem := range slices.Compact(problems) {
		t.Error(problem)
	}
}

func init() {
	for name, run := range map[string]func(*testing.T, *ruleProjectInventory){
		"no_request_statement_reads_a_copy":                              noRequestStatementReadsACopy,
		"no_statement_requests_nowait":                                   noStatementRequestsNowait,
		"no_statement_skips_a_locked_source":                             noStatementSkipsALockedSource,
		"every_lock_timeout_writer_is_listed":                            everyLockTimeoutWriterIsListed,
		"every_writer_of_a_cleared_table_holds_the_owner_or_room_lock":   everyWriterOfAClearedTableHoldsTheOwnerOrRoomLock,
		"every_child_is_written_apart_from_its_source":                   everyChildIsWrittenApartFromItsSource,
		"every_table_without_a_producer_is_listed":                       everyTableWithoutAProducerIsListed,
		"every_multi_row_write_of_a_cascade_table_is_ordered":            everyMultiRowWriteOfACascadeTableIsOrdered,
		"every_walk_key_update_is_named":                                 everyWalkKeyUpdateIsNamed,
		"no_statement_deletes_an_issue_or_moves_its_project":             noStatementDeletesAnIssueOrMovesItsProject,
		"no_statement_updates_a_post":                                    noStatementUpdatesAPost,
		"no_write_truncates_a_source":                                    noWriteTruncatesASource,
		"every_write_runs_at_read_committed":                             everyWriteRunsAtReadCommitted,
		"every_arm_call_is_reviewed":                                     everyArmCallIsReviewed,
		"every_block_delete_retries_a_deadlock":                          everyBlockDeleteRetriesADeadlock,
		"no_statement_changes_a_documents_address":                       noStatementChangesADocumentsAddress,
		"every_graph_nodes_write_keeps_its_tuples_copies":                everyGraphNodesWriteKeepsItsTuplesCopies,
		"every_fixture_that_removes_a_project_node_turns_the_copies_off": everyFixtureThatRemovesAProjectNodeTurnsTheCopiesOff,
		"every_fixture_registration_names_its_writer":                    everyFixtureRegistrationNamesItsWriter,
	} {
		ruleProjectSourceInventories[name] = run
	}
}

// These statements alone may use NOWAIT: bounded, background batches retry each refusal, so
// none reaches a client. A whole fill file is deliberately not an exemption. The first three are
// this change's (section 6, P15, P16); the last is the base's.
var projectNowaitSites = map[string]string{
	"internal/dispatch/store/rule_project_fill.go ruleProjectFillBatch":                         "R1's bounded fill batch retries 55P03 and 40P01",
	"internal/dispatch/store/priority_member_projects_fill.go drainPriorityMemberProjectsBatch": "P15's drain batch retries a table-lock refusal",
	"internal/dispatch/store/priority_member_projects_fill.go fillPriorityMemberProjectsBatch":  "P16's start-pass batch retries a table-lock refusal",
	"internal/dispatch/store/issue_sessions_fill.go tryFillIssueSessionsBatch":                  "the base's issue_sessions fill batch, not this change's: a refused table lock is tried again by the fill's next batch",
}
var projectNowait = regexp.MustCompile(`(?i)\b(?:for\s+(?:no\s+key\s+update|key\s+share|update|share)\b[^;]*\bnowait|lock\s+(?:table\s+)?[^;]*\bnowait)\b`)

func nowaitProblems(s sourcetest.Statement) []string {
	if projectNowait.MatchString(s.SQL) && projectNowaitSites[s.Site()] == "" {
		return []string{s.Site() + ": NOWAIT outside a listed retrying background batch: " + s.SQL}
	}
	return nil
}
func noStatementRequestsNowait(t *testing.T, _ *ruleProjectInventory) {
	projectControl(t, "requestsNowait", nowaitProblems)
	for s := range projectStatements(t, true) {
		reportProjectProblems(t, nowaitProblems(s))
	}
}

// projectLockTimeoutSites is every function of the module that sets lock_timeout: the base's, and
// the one arrival trigger of this change that section 6 bounds at 5 s, as the owner lock's
// registration trigger is bounded. No batch of this change keeps a lock_timeout (spec v82). A
// constant that holds the setting is listed through each function that uses it.
var projectLockTimeoutSites = map[string]string{
	"cmd/dispatch/startup_database.go searchFillTableHoldsRow":                                                       "the boot check's read of the search fill table bounds its ACCESS SHARE wait",
	"internal/cipher/enroll/serving.go Beat":                                                                         "the secrets broker's heartbeat bounds its waits on its own tables",
	"internal/cipher/requests/machine_state.go approvalLanded":                                                       "the broker's wait for a landed approval, bounded at half the run's time left (landedWait)",
	"internal/dispatch/api/artifact_removal.go removeArtifact":                                                       "5s: bounds the removal after the owner's lock (the base's removeArtifact contract)",
	"internal/dispatch/api/search.go embeddingProjectKeysFilled":                                                     "200ms: the progress row is no lookup source",
	"internal/dispatch/docs/service.go lockSettlementCursor":                                                         "100ms: a settlement's wait for the room's cursor, short against ShutdownDrainBudget",
	"internal/dispatch/store/repo_rename_pass.go rewriteRepoRenameLine":                                              "5s: a head line is retried at the next pass",
	"internal/dispatch/textversions/fill.go batch":                                                                   "5s: the text-version fill's own cursor and plain reads (batchBoundsQuery)",
	"internal/dispatch/store/migrations/20261115200014_owner_lock_legacy_gate.up.sql owner_lock_legacy_registration": "the base's registration trigger bounds its wait for the owner lock gate at 5s",
	"internal/dispatch/store/migrations/20261212195003_rule_project_arrivals.up.sql rule_project_registration":       "the registration's arrival trigger bounds its wait for R1's gate at 5s, as the owner lock's does (section 6, Arrivals)",
}
var lockTimeoutSetting = regexp.MustCompile(`(?i)\bset\s+(?:local\s+|session\s+)?lock_timeout\b|\bset_config\s*\(\s*'lock_timeout'`)
var lockTimeoutStart = regexp.MustCompile(`(?i)^\s*set\s+(?:local\s+|session\s+)?lock_timeout\s*(?:=|to)\s`)
var createdFunction = regexp.MustCompile(`(?i)\bcreate\s+(?:or\s+replace\s+)?function\s+(?:public\.)?([a-z_][a-z0-9_]*)`)

// setsLockTimeout reports a statement that sets lock_timeout: one the parser reads, or one that
// begins with SET lock_timeout. Prose that names the setting, such as an error message, is none.
func setsLockTimeout(sql string) bool {
	if !lockTimeoutSetting.MatchString(sql) {
		return false
	}
	if lockTimeoutStart.MatchString(sql) {
		return true
	}
	_, err := sourcetest.ParseSQL(sql)
	return err == nil
}

// lockTimeoutSites names the writers of a statement that sets lock_timeout: its function; for a
// package-level constant, each function users names; for a migration, the function it creates.
// A migration's own leading SET LOCAL, which the runner bounds it with, is no writer.
func lockTimeoutSites(s sourcetest.Statement, users map[string][]string) []string {
	if !setsLockTimeout(s.SQL) {
		return nil
	}
	if strings.Contains(s.Path, "/migrations/") {
		text := strings.ToLower(s.SQL)
		if m := createdFunction.FindStringSubmatch(text); m != nil {
			return []string{s.Path + " " + m[1]}
		}
		if strings.HasPrefix(strings.TrimSpace(text), "set local lock_timeout") {
			return nil
		}
		return []string{s.Path}
	}
	if s.Function == "" && s.Value != "" {
		if functions := users[filepath.ToSlash(filepath.Dir(s.Path))+" "+s.Value]; len(functions) > 0 {
			return functions
		}
	}
	return []string{s.Site()}
}

// constantUsers is, for each named package-level value, each function of its package whose body
// names it.
func constantUsers(t *testing.T, names map[string]bool) map[string][]string {
	t.Helper()
	users := map[string][]string{}
	for _, source := range sourceFacts(t).sources {
		path := ruleProjectPath(source.Path)
		dir := filepath.ToSlash(filepath.Dir(path))
		for _, decl := range source.File.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			named := map[string]bool{}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok && names[dir+" "+id.Name] && !named[id.Name] {
					named[id.Name] = true
					users[dir+" "+id.Name] = append(users[dir+" "+id.Name], path+" "+fn.Name.Name)
				}
				return true
			})
		}
	}
	return users
}

func everyLockTimeoutWriterIsListed(t *testing.T, _ *ruleProjectInventory) {
	projectControl(t, "setsLockTimeout", func(s sourcetest.Statement) []string {
		var p []string
		for _, site := range lockTimeoutSites(s, nil) {
			if projectLockTimeoutSites[site] == "" {
				p = append(p, site+": unlisted lock_timeout writer: "+s.SQL)
			}
		}
		return p
	})
	var writers []sourcetest.Statement
	names := map[string]bool{}
	for s := range projectStatements(t, true) {
		if setsLockTimeout(s.SQL) {
			writers = append(writers, s)
			if s.Function == "" && s.Value != "" {
				names[filepath.ToSlash(filepath.Dir(s.Path))+" "+s.Value] = true
			}
		}
	}
	users := constantUsers(t, names)
	seen := map[string]bool{}
	var problems []string
	for _, s := range writers {
		for _, site := range lockTimeoutSites(s, users) {
			seen[site] = true
			if projectLockTimeoutSites[site] == "" {
				problems = append(problems, site+": unlisted lock_timeout writer (no batch of this change keeps one, spec v82): "+s.SQL)
			}
		}
	}
	for site := range projectLockTimeoutSites {
		if !seen[site] {
			problems = append(problems, site+": listed as a lock_timeout writer, but sets none")
		}
	}
	reportProjectProblems(t, problems)
}

func projectSourceColumns(t *testing.T, i *ruleProjectInventory) map[string]map[string]bool {
	t.Helper()
	reads, _ := lookupDependencies(t, i.head.database)
	out := map[string]map[string]bool{}
	for _, columns := range reads {
		for _, c := range columns {
			if out[c.table] == nil {
				out[c.table] = map[string]bool{}
			}
			out[c.table][c.column] = true
		}
	}
	if len(out) == 0 {
		t.Error("the head has no lookup dependencies: T2 must create P2's SQL-standard lookups before the source inventory can read the class's sources")
	}
	return out
}
func skipSourceProblems(s sourcetest.Statement, sources map[string]map[string]bool) []string {
	if !strings.Contains(strings.ToLower(s.SQL), "skip locked") {
		return nil
	}
	tree, err := sourcetest.ParseSQL(s.SQL)
	if err != nil {
		if !namesATable(s.SQL, sources) {
			return nil
		}
		return []string{s.Site() + ": cannot read SKIP LOCKED statement: " + err.Error()}
	}
	var problems []string
	sourcetest.WalkSQL(tree.ProtoReflect(), func(m protoreflect.Message) {
		q, ok := m.Interface().(*pg.SelectStmt)
		if !ok || len(q.GetLockingClause()) == 0 {
			return
		}
		aliases := map[string]string{}
		for _, from := range q.GetFromClause() {
			sourcetest.WalkSQL(from.ProtoReflect(), func(m protoreflect.Message) {
				if r, ok := m.Interface().(*pg.RangeVar); ok {
					name := r.GetRelname()
					if r.GetAlias() != nil {
						name = r.GetAlias().GetAliasname()
					}
					aliases[name] = r.GetRelname()
				}
			})
		}
		for _, clause := range q.GetLockingClause() {
			l := clause.GetLockingClause()
			if l.GetWaitPolicy() != pg.LockWaitPolicy_LockWaitSkip {
				continue
			}
			tables := map[string]bool{}
			if len(l.GetLockedRels()) == 0 {
				for _, table := range aliases {
					tables[table] = true
				}
			} else {
				for _, rel := range l.GetLockedRels() {
					tables[aliases[rel.GetRangeVar().GetRelname()]] = true
				}
			}
			for table := range tables {
				if sources[table] == nil {
					continue
				}
				strength := l.GetStrength()
				if strength == pg.LockClauseStrength_LCS_FORUPDATE {
					if projectNowaitSites[s.Site()] == "" && !strings.Contains(s.Path, "/migrations/") {
						problems = append(problems, s.Site()+": FOR UPDATE SKIP LOCKED of lookup source "+table)
					}
				} else if strength == pg.LockClauseStrength_LCS_FORNOKEYUPDATE && !(s.Path == "internal/dispatch/store/ownerlock.go" && s.Value == "ownerLockTry") {
					problems = append(problems, s.Site()+": a second source skip conflicts with a lookup's above-READ-COMMITTED FOR SHARE hold on "+table+"; only ownerLockTry is reviewed")
				}
			}
		}
	})
	return problems
}

// namesATable reports whether text names one of the tables as a word: a statement assembled at
// run time that the parser refuses is reported only where it could touch one of them.
func namesATable(text string, tables map[string]map[string]bool, extra ...string) bool {
	text = strings.ToLower(text)
	for _, table := range append(slices.Collect(maps.Keys(tables)), extra...) {
		if regexp.MustCompile(`\b` + regexp.QuoteMeta(table) + `\b`).MatchString(text) {
			return true
		}
	}
	return false
}
func noStatementSkipsALockedSource(t *testing.T, i *ruleProjectInventory) {
	projectControl(t, "skipsIssue", func(s sourcetest.Statement) []string {
		return skipSourceProblems(s, map[string]map[string]bool{"issues": {"key": true}})
	})
	sources := projectSourceColumns(t, i)
	for s := range projectStatements(t, false) {
		reportProjectProblems(t, skipSourceProblems(s, sources))
	}
}

var ruleProjectUpdateSQL = regexp.MustCompile(`(?is)\bupdate\s+(?:only\s+)?(?:public\.)?([a-z_][a-z0-9_]*)\s+(?:(?:as\s+)?[a-z_][a-z0-9_]*\s+)?set\s+([^;]+)`)
var projectDelete = regexp.MustCompile(`(?i)\bdelete\s+from\s+(?:public\.)?([a-z_][a-z0-9_]*)\b`)

func changedColumns(sql string) map[string]map[string]bool {
	updates, err := sourcetest.Updates(sql)
	out := map[string]map[string]bool{}
	if err == nil {
		for _, update := range updates {
			if out[update.Table] == nil {
				out[update.Table] = map[string]bool{}
			}
			for _, column := range update.Columns {
				out[update.Table][column] = true
			}
		}
		return out
	}
	// A runtime value can leave a quoted expression incomplete in the source scanner's
	// text. Keep its spelled targets conservatively; never turn a lexer refusal into proof
	// that no followed column changes.
	for _, match := range ruleProjectUpdateSQL.FindAllStringSubmatch(sql, -1) {
		columns := map[string]bool{}
		for _, assignment := range regexp.MustCompile(`(?:^|,)\s*([a-z_][a-z0-9_]*)\s*=`).FindAllStringSubmatch(match[2], -1) {
			columns[assignment[1]] = true
		}
		out[match[1]] = columns
	}
	return out
}
func forbiddenUpdateProblems(s sourcetest.Statement, table string, columns []string) []string {
	for _, column := range columns {
		if changedColumns(s.SQL)[table][column] {
			return []string{s.Site() + ": updates " + table + "." + column + ": " + s.SQL}
		}
	}
	return nil
}
func noStatementChangesADocumentsAddress(t *testing.T, _ *ruleProjectInventory) {
	judge := func(s sourcetest.Statement) []string {
		return forbiddenUpdateProblems(s, "artifacts", []string{"slug", "ref_key", "issue_key", "project_key", "session_id"})
	}
	projectControl(t, "movesDocumentAddress", judge)
	for s := range projectStatements(t, false) {
		reportProjectProblems(t, judge(s))
	}
}
func noStatementDeletesAnIssueOrMovesItsProject(t *testing.T, _ *ruleProjectInventory) {
	judge := func(s sourcetest.Statement) []string {
		for _, m := range projectDelete.FindAllStringSubmatch(s.SQL, -1) {
			if m[1] == "issues" {
				return []string{s.Site() + ": deletes issues: " + s.SQL}
			}
		}
		return forbiddenUpdateProblems(s, "issues", []string{"key", "project_key"})
	}
	projectControl(t, "deletesIssue", judge)
	projectControl(t, "movesIssue", judge)
	for s := range projectStatements(t, false) {
		reportProjectProblems(t, judge(s))
	}
}
func noStatementUpdatesAPost(t *testing.T, _ *ruleProjectInventory) {
	judge := func(s sourcetest.Statement) []string {
		if changedColumns(s.SQL)["going_request_posts"] != nil {
			return []string{s.Site() + ": updates a post, whose ctid is a walk key: " + s.SQL}
		}
		return nil
	}
	projectControl(t, "updatesPost", judge)
	for s := range projectStatements(t, false) {
		reportProjectProblems(t, judge(s))
	}
}
func noWriteTruncatesASource(t *testing.T, i *ruleProjectInventory) {
	sources := projectSourceColumns(t, i)
	judge := func(s sourcetest.Statement) []string {
		if !regexp.MustCompile(`(?i)\btruncate\b`).MatchString(s.SQL) {
			return nil
		}
		tree, err := sourcetest.ParseSQL(s.SQL)
		if err != nil {
			if !namesATable(s.SQL, sources, "graph_nodes") {
				return nil
			}
			return []string{s.Site() + ": cannot read TRUNCATE: " + err.Error()}
		}
		var problems []string
		for _, w := range sourcetest.Writes(tree) {
			if w.Kind == "truncate" && (sources[w.Table] != nil || w.Table == "graph_nodes") {
				problems = append(problems, s.Site()+": truncates lookup source "+w.Table)
			}
		}
		return problems
	}
	projectControl(t, "truncatesNodes", judge)
	for s := range projectStatements(t, true) {
		reportProjectProblems(t, judge(s))
	}
}

// The request reach starts at every mounted handler, not only keyed or non-GET routes. Owner
// wrappers do not stop it. QueueSwitchedToOwner alone is forced owner even on the fast path.
func projectRequestFunctions(t *testing.T, g *lockGraph) map[*lockFunction]bool {
	t.Helper()
	reached := map[*lockFunction]bool{}
	var walk func(*lockFunction)
	walk = func(fn *lockFunction) {
		if fn == nil || reached[fn] {
			return
		}
		reached[fn] = true
		for _, call := range ownCalls(fn) {
			if calledFunctionName(g, call) == "store.QueueSwitchedToOwner" {
				continue
			}
			for _, next := range g.calleesAndPassed(call) {
				walk(next)
			}
		}
	}
	for _, handlers := range routeTableHandlers(t, g, func(string) bool { return true }) {
		for _, handler := range handlers {
			walk(handler)
		}
	}
	return reached
}

var copyReaderReasons = map[string]string{
	"internal/dispatch/api/project_scope.go projectOfComment":     "R3's resolver reads the copy only while reading acts, with its base fallback",
	"internal/dispatch/api/project_scope.go projectOfAsk":         "R3's resolver reads the copy only while reading acts, with its base fallback",
	"internal/dispatch/api/project_scope.go projectOfMessage":     "R3's resolver reads the copy only while reading acts, with its base fallback",
	"internal/dispatch/api/project_scope.go projectOfCheckResult": "R3's resolver reads the copy only while reading acts, with its base fallback",
	"internal/dispatch/refs/closure.go Closure":                   "R3's owner split of the closure, with the base branch while the viewer set is null",
}

// Evaluate the real helpers rather than treating their alias arguments as SQL row values.
func requestSQLConstants(t *testing.T, graph *lockGraph) map[string]string {
	t.Helper()
	builders := map[string]func(string) string{
		"asks.NodeStateOf":      asks.NodeStateOf,
		"asks.NodeAnswerColumn": asks.NodeAnswerColumn,
		"asks.NodeAnswerTextOf": asks.NodeAnswerTextOf,
		"store.CastableUUID":    store.CastableUUID,
		"api.askOpenOf":         askOpenOf,
	}
	// These are the executable alternatives selected by readPriorities, including every
	// fast-path inherited read; expanding only their literals loses predicates and joins.
	seeds := map[string]string{
		"api.priorityReadWalkQuery":        priorityReadWalkQuery,
		"api.prioritySummaryWalkQuery":     prioritySummaryWalkQuery,
		"api.priorityReadIssuesQuery":      priorityReadIssuesQuery,
		"api.prioritySummaryIssuesQuery":   prioritySummaryIssuesQuery,
		"api.priorityReadQuery":            priorityReadQuery,
		"api.prioritySummaryQuery":         prioritySummaryQuery,
		"api.priorityReadProjectsQuery":    priorityReadProjectsQuery,
		"api.prioritySummaryProjectsQuery": prioritySummaryProjectsQuery,
	}
	for _, source := range graph.sources {
		ast.Inspect(source.File, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || len(call.Args) != 1 {
				return true
			}
			if calledFunctionName(graph, call) == "strconv.Itoa" {
				if value := graph.info.Types[call.Args[0]].Value; value != nil && value.Kind() == constant.Int {
					seeds[sourcetest.CallKey(source.File.Name.Name, call)] = value.ExactString()
				}
				return true
			}
			build := builders[calledFunctionName(graph, call)]
			if build == nil {
				return true
			}
			alias, known := sourcetest.LiteralText(call.Args[0], source.File.Name.Name, graph.constants)
			if known {
				seeds[sourcetest.CallKey(source.File.Name.Name, call)] = build(alias)
			}
			return true
		})
	}
	// Provenance stays on the reviewed listing fragments so a shared caller cannot
	// exempt another request-role read of inherited.
	for _, name := range []string{"issueAdvancesTermsStored", "issueAdvancesFilterTermsStored"} {
		key := "api." + name
		value, held := graph.constants[key]
		if !held {
			t.Errorf("R4's inherited reader %s is missing", name)
			continue
		}
		seeds[key] = regexp.MustCompile(`\binherited\b`).ReplaceAllString(value, "__reviewed_priority_inherited")
	}
	constants, err := sourcetest.StringConstants(sourceFacts(t).sources, seeds)
	if err != nil {
		t.Fatal(err)
	}
	return constants
}

func noRequestStatementReadsACopy(t *testing.T, i *ruleProjectInventory) {
	class := map[string]bool{"priority_members": true}
	for _, table := range i.class {
		if _, outside := leftOutOfTheClass[table]; !outside {
			class[table] = true
		}
	}
	columns := map[string]map[string]bool{}
	for table, fields := range i.base.columns {
		columns[table] = map[string]bool{}
		for field := range fields {
			columns[table][field] = true
		}
	}
	judge := func(s sourcetest.Statement) []string {
		p, err := sourcetest.CopyReads(s.SQL, class, columns, false)
		if err != nil {
			return []string{s.Site() + ": cannot parse candidate copy read: " + err.Error()}
		}
		return p
	}
	for _, name := range []string{"readsWholeOwed", "readsUnlistedCopy", "readsMemberProjects", "leaveHeadsUnread", "queueSessionProject", "returningWhole", "returnsJSONPayload", "filtersOnInherited", "ordersOnInherited", "passesWholeToFunction", "returnsNestedWhole", "returnsRowJSONField", "readsUnqualifiedInherited", "populatedRecordWhole", "countFiltersOnInherited", "countOrdersOnInherited"} {
		projectControl(t, name, judge)
	}
	for _, name := range []string{"returnsNamedBase", "extractsBaseJSON", "outputsNullCopyAlias", "returningNamed", "derivedInheritedIsBase", "unnestBesideMembers", "populatedRecordNamedBase", "countsWithoutCopying", "projectsSameNamedColumn"} {
		projectPassingControl(t, name, judge)
	}
	g := copyLockGraph(t)
	constants := requestSQLConstants(t, g)
	builders := sourcetest.StringBuilders(g.sources)
	reached := projectRequestFunctions(t, g)
	checked := 0
	for fn := range reached {
		path := ruleProjectPath(fn.source.Path)
		if filepath.IsAbs(path) {
			path, _ = filepath.Rel(g.root, fn.source.Path)
			path = filepath.ToSlash(path)
		}
		name := declaringFunction(fn)
		parts := strings.Split(name, ".")
		name = parts[len(parts)-1]
		if copyReaderReasons[path+" "+name] != "" || strings.Contains(path, "/graphcensus/") || fn.pkg == "asof" {
			continue
		}
		for _, candidate := range sourcetest.SQLCandidatesIn(fn.body, fn.pkg, constants, builders) {
			sql := candidate.SQL
			if candidate.Err != nil {
				t.Errorf("%s %s: cannot assemble candidate copy read: %v: %s", path, name, candidate.Err, sql)
				continue
			}
			if !sourcetest.NamesColumn(sql) && !strings.Contains(sql, "*") && !strings.Contains(sql, "to_json") && !strings.Contains(sql, "row_to_json") {
				continue
			}
			p, err := sourcetest.CopyReads(sql, class, columns, false)
			if err != nil {
				if sourcetest.NamesColumn(sql) {
					t.Errorf("%s %s: cannot parse candidate copy read: %v: %s", path, name, err, sql)
				}
				continue
			}
			checked++
			for _, problem := range p {
				t.Errorf("%s %s: %s: %s", path, name, problem, sql)
			}
			if bound, err := asof.Bind(sql, asof.CutAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))); err == nil && bound != sql {
				p, err := sourcetest.CopyReads(bound, class, columns, false)
				if err != nil {
					t.Errorf("%s %s bound at a cut: %v", path, name, err)
				}
				for _, problem := range p {
					t.Errorf("%s %s bound at a cut: %s", path, name, problem)
				}
			}
		}
	}
	// Instantiate every shadow, not just those the candidate queries above happened to use.
	// A whole-row inner shadow is safe only because this outer query lists base columns.
	cut := asof.CutAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	for _, table := range asof.ShadowedTables() {
		var projection []string
		for _, column := range slices.Sorted(maps.Keys(i.base.columns[table])) {
			projection = append(projection, pgx.Identifier{column}.Sanitize())
		}
		if len(projection) == 0 {
			t.Errorf("shadow %s has no catalog columns to project", table)
			continue
		}
		query := "select " + strings.Join(projection, ", ") + " from " + pgx.Identifier{table}.Sanitize()
		bound, err := asof.Bind(query, cut)
		if err != nil || bound == query {
			t.Errorf("shadow %s was not bound: %v", table, err)
			continue
		}
		problems, err := sourcetest.CopyReads(bound, class, columns, false)
		if err != nil {
			t.Errorf("shadow %s: %v", table, err)
		}
		for _, problem := range problems {
			t.Errorf("shadow %s: %s", table, problem)
		}
	}
	for _, s := range sourcetest.SQLFiles(t, sourcetest.ModuleRoot, false) {
		if reason := requestSQLFileReasons[ruleProjectPath(s.Path)]; reason != "" {
			continue
		}
		if sourcetest.SQLStart.MatchString(strings.TrimSpace(s.SQL)) {
			reportProjectProblems(t, judge(s))
		}
	}
	t.Logf("checked %d request-reachable copy/whole-row candidates, including each accepted asof.Bind form", checked)
}

var explicitCopyColumn = regexp.MustCompile(`(?i)\b(?:rule_project|target_rule_project|from_rule_project|to_rule_project|rule_projects)\b`)

var requestSQLFileReasons = map[string]string{
	"internal/dispatch/deliveryaudit/comments.sql": "operator-run psql audit, not reachable from a request handler",
	"internal/dispatch/deliveryaudit/trace.sql":    "operator-run psql trace, not reachable from a request handler",
}

// Each source/child pair is read from the lookups and their P4 callers, not a second class list.
func projectChildren(t *testing.T, i *ruleProjectInventory) (map[string]map[string]bool, map[string]map[string]bool) {
	t.Helper()
	children, columns := sourcetest.LookupChildren(t, i.head.database.Pool)
	if len(children) == 0 {
		t.Error("T2 has not created the lookup/P4 dependencies needed to inventory source/child statements")
	}
	return children, columns
}
func mixedSourceProblems(s sourcetest.Statement, children map[string]map[string]bool, sourceColumns ...map[string]map[string]bool) []string {
	writes, err := sourcetest.MutationTargets(s.SQL)
	if err != nil {
		return nil
	}
	var problems []string
	for _, source := range writes {
		if source.Kind != "insert" && source.Kind != "update" {
			continue
		}
		if source.Kind == "update" && len(sourceColumns) > 0 {
			followed := false
			for _, column := range source.Columns {
				followed = followed || sourceColumns[0][source.Table][column]
			}
			if !followed {
				continue
			}
		}
		for _, child := range writes {
			if children[source.Table][child.Table] {
				problems = append(problems, s.Site()+": writes source "+source.Table+" and child "+child.Table+" together")
			}
		}
	}
	return problems
}
func everyChildIsWrittenApartFromItsSource(t *testing.T, i *ruleProjectInventory) {
	projectControl(t, "writesSourceAndChild", func(s sourcetest.Statement) []string {
		return mixedSourceProblems(s, map[string]map[string]bool{"artifacts": {"artifact_versions": true}})
	})
	children, columns := projectChildren(t, i)
	g := copyLockGraph(t)
	for fn := range projectRequestFunctions(t, g) {
		if fn.name == "graphstore.nodeArm" { // its callers' node kinds and roles are held by every_arm_call_is_reviewed
			continue
		}
		for _, sql := range sourcetest.SQLStatementsIn(fn.body, fn.pkg, g.constants) {
			reportProjectProblems(t, mixedSourceProblems(sourcetest.Statement{Path: fn.source.Path, Function: fn.name, SQL: sql}, children, columns))
		}
	}
}

var noProducerReasons = map[string]string{"pull_request_texts": "no server insert; external texts, then the rename pass updates/deletes them", "pull_request_attribution_moves": "no server insert; migration makes it empty; the rename pass moves its repo"}

func producerProblems(class []string, inserts map[string]bool) []string {
	var p []string
	for _, table := range class {
		if _, outside := leftOutOfTheClass[table]; outside {
			continue
		}
		reason, listed := noProducerReasons[table]
		if !inserts[table] && !listed {
			p = append(p, table+": no server INSERT and no direct-SQL fixture reason")
		}
		if inserts[table] && listed {
			p = append(p, table+": gained a server INSERT: remove its direct-SQL exception ("+reason+")")
		}
	}
	return p
}

// runtimeInsertPrefix matches a literal that ends where an INSERT's table goes.
var runtimeInsertPrefix = regexp.MustCompile(`(?is)\binsert\s+into\s+(?:public\.)?$`)
var tableName = regexp.MustCompile(`^(?:public\.)?([a-z_][a-z0-9_]*)$`)

// unresolvedInsertReasons are the files whose INSERT takes its table from its caller alone, none
// of them a table of Dispatch's schema.
var unresolvedInsertReasons = map[string]string{
	"internal/pgmigrate/identity.go": "the migration runner's version table, which the runner's caller names; no Dispatch table",
}

// runtimeInserts resolves each INSERT whose table a Go expression supplies at run time: a
// constant, a field the package sets from string literals (a kind's table map, as the item
// blocks' itemTables), or a call on one literal. It returns the tables, the functions holding
// such an insert, and each site whose table it cannot resolve.
func runtimeInserts(sources []sourcetest.Source, constants map[string]string, relative func(string) string) (map[string]bool, map[string]bool, []string) {
	fields := map[string]map[string][]string{}
	for _, source := range sources {
		dir := filepath.Dir(source.Path)
		ast.Inspect(source.File, func(n ast.Node) bool {
			kv, ok := n.(*ast.KeyValueExpr)
			if !ok {
				return true
			}
			key, ok := kv.Key.(*ast.Ident)
			if !ok {
				return true
			}
			if value, known := sourcetest.LiteralText(kv.Value, source.File.Name.Name, constants); known {
				if fields[dir] == nil {
					fields[dir] = map[string][]string{}
				}
				fields[dir][key.Name] = append(fields[dir][key.Name], strings.TrimSpace(value))
			}
			return true
		})
	}
	tables, functions := map[string]bool{}, map[string]bool{}
	var unresolved []string
	for _, source := range sources {
		dir, path, pkg := filepath.Dir(source.Path), relative(source.Path), source.File.Name.Name
		resolve := func(expression ast.Expr) []string {
			if text, known := sourcetest.LiteralText(expression, pkg, constants); known {
				return []string{strings.TrimSpace(text)}
			}
			switch e := expression.(type) {
			case *ast.SelectorExpr:
				return fields[dir][e.Sel.Name]
			case *ast.CallExpr:
				if len(e.Args) == 1 {
					if literal, ok := e.Args[0].(*ast.BasicLit); ok && literal.Kind == token.STRING {
						value, _ := strconv.Unquote(literal.Value)
						return []string{value}
					}
				}
			}
			return nil
		}
		for _, decl := range source.File.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				b, ok := n.(*ast.BinaryExpr)
				if !ok || b.Op != token.ADD {
					return true
				}
				left := b.X
				for inner, ok := left.(*ast.BinaryExpr); ok && inner.Op == token.ADD; inner, ok = left.(*ast.BinaryExpr) {
					left = inner.Y
				}
				literal, ok := left.(*ast.BasicLit)
				if !ok || literal.Kind != token.STRING {
					return true
				}
				if text, err := strconv.Unquote(literal.Value); err != nil || !runtimeInsertPrefix.MatchString(text) {
					return true
				}
				functions[path+" "+fn.Name.Name] = true
				candidates := resolve(b.Y)
				for _, candidate := range candidates {
					if m := tableName.FindStringSubmatch(candidate); m != nil {
						tables[m[1]] = true
					} else {
						candidates = nil
						break
					}
				}
				if len(candidates) == 0 && unresolvedInsertReasons[path] == "" {
					unresolved = append(unresolved, fmt.Sprintf("%s:%d %s: INSERT into a table named at run time that the inventory cannot resolve", path, source.Positions.Position(b.Pos()).Line, fn.Name.Name))
				}
				return true
			})
		}
	}
	return tables, functions, unresolved
}

// everyTableWithoutAProducerIsListed (section 6, "Walk"): each table of the class into which no
// server statement inserts is listed with its reason, and no listed table gains one. A server
// statement is a Go statement outside cmd/ or a function of the head (a trigger, or a function a
// statement calls); a Go insert whose table is assembled at run time is resolved, and one that
// cannot be fails at its site, never counts its table as producer-less.
func everyTableWithoutAProducerIsListed(t *testing.T, i *ruleProjectInventory) {
	g := copyLockGraph(t)
	var sources []sourcetest.Source
	for _, source := range g.sources {
		if !strings.Contains(source.Path, "/cmd/") {
			sources = append(sources, source)
		}
	}
	control := parseRuleProjectFixture(t, "runtime_insert_control.go.txt")
	controlConstants, err := sourcetest.StringConstants([]sourcetest.Source{control})
	if err != nil {
		t.Fatal(err)
	}
	controlTables, _, controlUnresolved := runtimeInserts([]sourcetest.Source{control}, controlConstants, ruleProjectPath)
	sourcetest.RequireControl(t, "insert into a table its caller names", controlUnresolved)
	if !controlTables["comment_blocks"] || !controlTables["ask_blocks"] {
		t.Errorf("the run-time insert control's kind map resolves to %v, want comment_blocks and ask_blocks", controlTables)
	}
	relative := func(path string) string {
		if rel, err := filepath.Rel(g.root, path); err == nil && filepath.IsAbs(path) {
			return filepath.ToSlash(rel)
		}
		return ruleProjectPath(path)
	}
	inserts, runtime, unresolved := runtimeInserts(sources, g.constants, relative)
	reportProjectProblems(t, unresolved)
	for _, source := range sources {
		path := relative(source.Path)
		for _, located := range sourcetest.SQLStatementsByFunction(source.File, g.constants) {
			if !strings.Contains(located.Statement, "insert") {
				continue
			}
			writes, err := sourcetest.MutationTargets(located.Statement)
			if err != nil {
				continue
			}
			for _, w := range writes {
				if w.Kind != "insert" {
					continue
				}
				if m := tableName.FindStringSubmatch(w.Table); m != nil {
					inserts[m[1]] = true
				} else if !runtime[path+" "+located.Function] && unresolvedInsertReasons[path] == "" {
					t.Errorf("%s %s: INSERT whose table the inventory cannot read: %s", path, located.Function, located.Statement)
				}
			}
		}
	}
	for _, f := range i.head.functions {
		for _, m := range regexp.MustCompile(`(?i)\binsert\s+into\s+(?:public\.)?([a-z_][a-z0-9_]*)`).FindAllStringSubmatch(f.source, -1) {
			inserts[strings.ToLower(m[1])] = true
		}
	}
	projectControl(t, "addsProducer", func(s sourcetest.Statement) []string {
		control := maps.Clone(inserts)
		tree, err := sourcetest.ParseSQL(s.SQL)
		if err != nil {
			return []string{err.Error()}
		}
		for _, w := range sourcetest.Writes(tree) {
			control[w.Table] = true
		}
		return producerProblems([]string{"pull_request_texts"}, control)
	})
	reportProjectProblems(t, producerProblems(i.class, inserts))
}

// Walk keys are the primary-key cursors, not every unique index a table happens to hold.
// The store's generated-line inventory applies the same reader to every repoRenameLines step.
func everyWalkKeyUpdateIsNamed(t *testing.T, inventory *ruleProjectInventory) {
	walk, inputs := sourcetest.RuleKeys(t, inventory.base.database.Pool)
	class := map[string]bool{}
	for _, table := range inventory.class {
		if _, own := ownProjectColumnTables[table]; own {
			continue
		}
		if _, outside := leftOutOfTheClass[table]; !outside {
			class[table] = true
		}
	}
	judge := func(statement sourcetest.Statement) []string {
		return sourcetest.WalkUpdateProblems(statement, class, walk, inputs)
	}
	projectControl(t, "movesWalkKey", judge)
	for statement := range projectStatements(t, false) {
		reportProjectProblems(t, judge(statement))
	}
}

// planOrderedCascadeTables are the tables of section 5's "two such places at 6cf180dc": a
// derivation of the cascades that loses one of them has lost a production source write.
var planOrderedCascadeTables = []string{"refs", "pull_request_reads_owed", "pull_request_texts"}

// everyMultiRowWriteOfACascadeTableIsOrdered (section 5, "A common lock order for several
// rows"): each module statement that deletes or updates several rows of a table a production
// cascade sets takes those rows first, in the same statement, in the table's primary-key order.
// The rename pass builds its statements at run time; store's subtest of this name reads each
// built step, the two reviewed pull_request_reads_owed steps among them.
func everyMultiRowWriteOfACascadeTableIsOrdered(t *testing.T, i *ruleProjectInventory) {
	keys := sourcetest.PrimaryKeys(t, i.head.database.Pool)
	judgeRefs := func(s sourcetest.Statement) []string {
		return sourcetest.OrderedWriteProblems(s, map[string]bool{"refs": true}, keys)
	}
	for _, name := range []string{"unorderedRefs", "lockWithoutWriting", "lockOutOfKeyOrder", "lockNotRead", "lockReadByExists", "lockOfOtherRows", "lockTooWeakForDelete", "lockSkipsLocked"} {
		projectControl(t, name, judgeRefs)
	}
	for _, name := range []string{"orderedRefsDelete", "orderedRefsUpdate", "oneRefDelete"} {
		projectPassingControl(t, name, judgeRefs)
	}
	cascade, derivation := sourcetest.CascadeTables(t, i.head.database.Pool, projectStatements(t, false))
	t.Logf("cascade tables derived from %s", derivation)
	for _, table := range slices.Sorted(maps.Keys(cascade)) {
		t.Logf("cascade table %s: %s", table, cascade[table])
	}
	for _, table := range planOrderedCascadeTables {
		if cascade[table] == "" {
			t.Errorf("no production cascade sets %s, which section 5 names as a table production cascades set", table)
		}
	}
	tables := map[string]bool{}
	for table := range cascade {
		tables[table] = true
	}
	for s := range projectStatements(t, false) {
		reportProjectProblems(t, sourcetest.OrderedWriteProblems(s, tables, keys))
	}
}

// projectPassingControl requires the judge to accept the named control.
func projectPassingControl(t *testing.T, name string, judge func(sourcetest.Statement) []string) {
	t.Helper()
	found := false
	for _, s := range projectControls(t) {
		if s.Function == name {
			found = true
			if p := judge(s); len(p) > 0 {
				t.Errorf("passing control %s refused: %v", name, p)
			} else {
				t.Logf("passing control %s accepted", name)
			}
		}
	}
	if !found {
		t.Fatalf("no passing control named %s", name)
	}
}

// Values, not just BeginTx's spelling, are checked: a nonliteral TxOptions at a call must resolve
// to a literal declaration or parameter carrier, otherwise it cannot prove a read-only snapshot.
func txOptionsType(expression ast.Expr) bool {
	selector, ok := expression.(*ast.SelectorExpr)
	return ok && selector.Sel.Name == "TxOptions"
}
func optionWord(expression ast.Expr) string {
	if selected, ok := expression.(*ast.SelectorExpr); ok {
		return selected.Sel.Name
	}
	if literal, ok := expression.(*ast.BasicLit); ok {
		return strings.Trim(literal.Value, "\"`")
	}
	return ""
}
func optionsProblems(source sourcetest.Source, known map[string]ast.Expr) []string {
	var problems []string
	at := func(node ast.Node, why string) {
		problems = append(problems, fmt.Sprintf("%s:%d: %s", source.Path, source.Positions.Position(node.Pos()).Line, why))
	}
	var readable func(ast.Expr, map[*ast.Object]bool) bool
	readable = func(expression ast.Expr, seen map[*ast.Object]bool) bool {
		switch value := expression.(type) {
		case *ast.CompositeLit:
			return txOptionsType(value.Type)
		case *ast.Ident:
			if value.Obj == nil {
				_, ok := known[source.File.Name.Name+"."+value.Name]
				return ok
			}
			if seen[value.Obj] {
				return false
			}
			seen[value.Obj] = true
			switch declaration := value.Obj.Decl.(type) {
			case *ast.Field:
				return txOptionsType(declaration.Type) // checked at every caller, not an exemption for a new value
			case *ast.ValueSpec:
				if len(declaration.Values) == 0 {
					return txOptionsType(declaration.Type)
				}
				for index, name := range declaration.Names {
					if name.Name == value.Name && index < len(declaration.Values) {
						return readable(declaration.Values[index], seen)
					}
				}
			case *ast.AssignStmt:
				for index, left := range declaration.Lhs {
					if name, ok := left.(*ast.Ident); ok && name.Name == value.Name && index < len(declaration.Rhs) {
						return readable(declaration.Rhs[index], seen)
					}
				}
			}
		}
		return false
	}
	ast.Inspect(source.File, func(node ast.Node) bool {
		if literal, ok := node.(*ast.CompositeLit); ok && txOptionsType(literal.Type) {
			higher, readOnly := false, false
			for _, element := range literal.Elts {
				field, ok := element.(*ast.KeyValueExpr)
				if !ok {
					at(literal, "positional TxOptions cannot prove its isolation/access mode")
					continue
				}
				name, ok := field.Key.(*ast.Ident)
				if !ok {
					continue
				}
				word := optionWord(field.Value)
				switch name.Name {
				case "IsoLevel":
					switch word {
					case "RepeatableRead", "Serializable", "repeatable read", "serializable":
						higher = true
					case "", "ReadCommitted", "ReadUncommitted", "read committed", "read uncommitted":
						if word == "" {
							if _, ok := field.Value.(*ast.BasicLit); !ok {
								at(field, "nonliteral TxOptions.IsoLevel")
							}
						}
					default:
						at(field, "unrecognized TxOptions.IsoLevel")
					}
				case "AccessMode":
					readOnly = word == "ReadOnly" || word == "read only"
				case "BeginQuery":
					query, known := sourcetest.LiteralText(field.Value, source.File.Name.Name, nil)
					if !known {
						at(field, "nonliteral TxOptions.BeginQuery")
					} else if regexp.MustCompile(`(?i)\b(?:repeatable read|serializable)\b`).MatchString(query) && !strings.Contains(strings.ToLower(query), "read only") {
						at(field, "BeginQuery requests a writable snapshot above READ COMMITTED")
					}
				}
			}
			if higher && !readOnly {
				at(literal, "transaction above READ COMMITTED is not read-only")
			}
		}
		if call, ok := node.(*ast.CallExpr); ok {
			option := -1
			switch functionLeaf(call.Fun) {
			case "BeginTx":
				option = 1
			case "BeginTxFunc":
				option = 2
			}
			if option >= 0 && (len(call.Args) <= option || !readable(call.Args[option], map[*ast.Object]bool{})) {
				at(call, "transaction options cannot be read as a literal or a checked parameter carrier")
			}
		}
		if assignment, ok := node.(*ast.AssignStmt); ok {
			for index, left := range assignment.Lhs {
				field, ok := left.(*ast.SelectorExpr)
				if !ok || index >= len(assignment.Rhs) || !readable(field.X, map[*ast.Object]bool{}) {
					continue
				}
				word := optionWord(assignment.Rhs[index])
				switch field.Sel.Name {
				case "IsoLevel":
					if word != "ReadCommitted" && word != "ReadUncommitted" && word != "read committed" && word != "read uncommitted" {
						at(assignment, "mutated isolation is not a READ COMMITTED literal")
					}
				case "AccessMode":
					if word != "ReadOnly" && word != "read only" {
						at(assignment, "a checked snapshot's access mode may become writable")
					}
				case "BeginQuery":
					call, ok := assignment.Rhs[index].(*ast.CallExpr)
					if ruleProjectPath(source.Path) != "internal/dispatch/store/viewer.go" || !ok || functionLeaf(call.Fun) != "beginWith" {
						at(assignment, "unreviewed dynamic BeginQuery")
					}
				}
			}
		}
		return true
	})
	return problems
}
func everyWriteRunsAtReadCommitted(t *testing.T, _ *ruleProjectInventory) {
	fixture := parseRuleProjectFixture(t, "transaction_controls.go.txt")
	sourcetest.RequireControl(t, "v2 asks with ReadOnly removed", optionsProblems(fixture, nil))
	f := sourceFacts(t)
	known := map[string]ast.Expr{}
	for _, source := range f.sources {
		for _, decl := range source.File.Decls {
			general, ok := decl.(*ast.GenDecl)
			if !ok {
				continue
			}
			for _, spec := range general.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || len(value.Values) != len(value.Names) {
					continue
				}
				for index, name := range value.Names {
					if literal, ok := value.Values[index].(*ast.CompositeLit); ok && txOptionsType(literal.Type) {
						known[source.File.Name.Name+"."+name.Name] = literal
					}
				}
			}
		}
	}
	foundAskSnapshot := false
	for _, source := range f.sources {
		reportProjectProblems(t, optionsProblems(source, known))
		if strings.HasSuffix(source.Path, "/api/v2_asks.go") {
			ast.Inspect(source.File, func(node ast.Node) bool {
				literal, ok := node.(*ast.CompositeLit)
				if !ok || !txOptionsType(literal.Type) {
					return true
				}
				removed := false
				copy := *literal
				copy.Elts = nil
				for _, element := range literal.Elts {
					if field, ok := element.(*ast.KeyValueExpr); ok {
						if name, ok := field.Key.(*ast.Ident); ok && name.Name == "AccessMode" && optionWord(field.Value) == "ReadOnly" {
							removed = true
							continue
						}
					}
					copy.Elts = append(copy.Elts, element)
				}
				if removed {
					foundAskSnapshot = true
					control := fixture
					control.File = &ast.File{Name: source.File.Name, Decls: []ast.Decl{&ast.GenDecl{Specs: []ast.Spec{&ast.ValueSpec{Names: []*ast.Ident{ast.NewIdent("snapshot")}, Values: []ast.Expr{&copy}}}}}}
					control.Positions = source.Positions
					sourcetest.RequireControl(t, "the head's v2 asks snapshot with ReadOnly removed", optionsProblems(control, nil))
				}
				return true
			})
		}
	}
	if !foundAskSnapshot {
		t.Error("v2_asks.go has no ReadOnly snapshot for the required negative control")
	}
	for statement := range projectStatements(t, false) {
		sql := strings.ToLower(statement.SQL)
		if regexp.MustCompile(`\bset\s+(?:local\s+|session\s+)?default_transaction_isolation\b|\bset_config\s*\(\s*'default_transaction_isolation'`).MatchString(sql) {
			t.Errorf("%s sets default_transaction_isolation: %s", statement.Site(), sql)
		}
		if regexp.MustCompile(`\b(?:isolation level\s+|set_config\s*\(\s*'transaction_isolation'\s*,\s*')(?:(?:repeatable read)|serializable)`).MatchString(sql) && !strings.Contains(sql, "read only") {
			t.Errorf("%s requests a writable isolation above READ COMMITTED: %s", statement.Site(), sql)
		}
	}
}

// Arm review rows state the possible node kinds and role, not merely which file is allowed.
type projectArmReview struct {
	nodes, role    string
	project, owner bool
}

var projectArmReviews = map[string]projectArmReview{
	"outbox.recordBatch":                        {"person, session, role and page", "system pool", false, true},
	"outbox.recordFallbackCopies":               {"person/session delivery facts", "system pool", false, true},
	"asks.queueFollow":                          {"session only", "Follow as owner; PlannedFollow.Queue as request", false, false},
	"asks.queueActorFollowerNode":               {"session only", "Follow as owner", false, true},
	"docs.settlementReconciliation.claimCopies": {"none (claims only)", "caller's role", false, false},
	"docs.issueRestore.writeFacts":              {"person nodes without project or parties; restored tuples and claims", "system-only decisions restore", false, true},
	"graphcensus.writeRoleBatch":                {"role/page without project", "system pool", false, true},
	"graphcensus.writeSessionBatch":             {"session without project", "system pool", false, true},
	"graphstore.QueueAuthored":                  {"person/session without project", "selected by actor", false, false},
	"graphstore.QueueSessionRecorded":           {"session without project", "owner", false, true},
}

func armCallProblems(source sourcetest.Source, seen map[string]bool) []string {
	var p []string
	for _, decl := range source.File.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok {
			continue
		}
		for _, call := range sourcetest.CallsNames(fn.Body) {
			if call != "WriteArms" && call != "WriteArmsUncaused" {
				continue
			}
			key := source.File.Name.Name + "." + sourcetest.FunctionName(fn)
			if seen != nil {
				seen[key] = true
			}
			review, listed := projectArmReviews[key]
			if !listed {
				p = append(p, source.Path+" "+key+": unreviewed "+call+" caller: state the node kinds and the statement's role")
			} else if review.project && !review.owner {
				p = append(p, key+": project-bearing "+review.nodes+" arms run as "+review.role+", not as owner")
			}
		}
	}
	return p
}
func everyArmCallIsReviewed(t *testing.T, _ *ruleProjectInventory) {
	fixture := parseRuleProjectFixture(t, "arm_control.go.txt")
	sourcetest.RequireControl(t, "unlisted qualified and same-package arm calls", armCallProblems(fixture, nil))
	seen := map[string]bool{}
	for _, source := range sourceFacts(t).sources {
		reportProjectProblems(t, armCallProblems(source, seen))
	}
	for key := range projectArmReviews {
		if !seen[key] {
			t.Errorf("reviewed arm caller %s has no WriteArms/WriteArmsUncaused call at this head", key)
		}
	}
}

func projectCallName(graph *lockGraph, fn *lockFunction, call *ast.CallExpr) string {
	if name := calledFunctionName(graph, call); name != "" {
		return name
	}
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fn.pkg + "." + fun.Name
	case *ast.SelectorExpr:
		if qualifier, ok := fun.X.(*ast.Ident); ok {
			return qualifier.Name + "." + fun.Sel.Name
		}
	}
	return ""
}
func blockRetryProblems(graph *lockGraph) []string {
	type incoming struct {
		caller  *lockFunction
		retried bool
	}
	reverse := map[*lockFunction][]incoming{}
	returnsTx := map[*lockFunction]bool{}
	for object, fn := range graph.declared {
		results := object.Signature().Results()
		for index := range results.Len() {
			if results.At(index).Type().String() == "github.com/jackc/pgx/v5.Tx" {
				returnsTx[fn] = true
			}
		}
	}
	var seeds []*lockFunction
	begins := map[*lockFunction]bool{}
	for _, fn := range graph.functions {
		for _, call := range ownCalls(fn) {
			name := projectCallName(graph, fn, call)
			if name == "refs.PlanBlocks" || name == "refs.IndexBlocks" {
				seeds = append(seeds, fn)
			}
			callees := graph.calleesAndPassed(call)
			if len(callees) == 0 {
				if callee := graph.named[name]; callee != nil {
					callees = append(callees, callee)
				}
			}
			switch functionLeaf(call.Fun) {
			case "Begin", "BeginTx", "BeginFunc", "BeginTxFunc":
				begins[fn] = true
			}
			for _, callee := range callees {
				reverse[callee] = append(reverse[callee], incoming{fn, name == "store.RetryDeadlock"})
				if returnsTx[callee] {
					begins[fn] = true
				}
			}
		}
	}
	var problems []string
	seen := map[*lockFunction]bool{}
	var walk func(*lockFunction)
	walk = func(fn *lockFunction) {
		if seen[fn] {
			return
		}
		seen[fn] = true
		if begins[fn] {
			problems = append(problems, fn.name+": reaches refs.PlanBlocks/IndexBlocks but begins its transaction without store.RetryDeadlock")
			return
		}
		for _, edge := range reverse[fn] {
			if !edge.retried {
				walk(edge.caller)
			}
		}
	}
	for _, fn := range seeds {
		walk(fn)
	}
	if len(seeds) == 0 {
		problems = append(problems, "the call graph found no refs.PlanBlocks/IndexBlocks call")
	}
	return problems
}
func functionLeaf(expr ast.Expr) string {
	switch f := expr.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}
func everyBlockDeleteRetriesADeadlock(t *testing.T, _ *ruleProjectInventory) {
	graph := copyLockGraph(t)
	fixture := parseRuleProjectFixture(t, "retry_control.go.txt")
	control := *graph
	control.functions = nil
	control.named = map[string]*lockFunction{}
	control.literals = map[*ast.FuncLit]*lockFunction{}
	for _, decl := range fixture.File.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
			function := &lockFunction{name: "docs." + fn.Name.Name, pkg: "docs", body: fn.Body, source: fixture}
			control.add(function)
			control.named[function.name] = function
			control.addLiterals(fixture, "docs", fn.Body, function.name)
		}
	}
	problems := blockRetryProblems(&control)
	sourcetest.RequireControl(t, "version write without retry", problems)
	if !slices.ContainsFunc(problems, func(problem string) bool { return strings.HasPrefix(problem, "docs.versionWrite:") }) {
		t.Errorf("the reverse walk did not name versionWrite: %v", problems)
	}
	if slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, "versionWriteRetried:") }) {
		t.Errorf("the reverse walk refused a retry-protected callback: %v", problems)
	}
	reportProjectProblems(t, blockRetryProblems(graph))
}

// graph_nodes has no cascade trigger (P12); every writer is reviewed, and each project-bearing
// insert/fill must lock and repair tuples in its own batch. Migration schema nodes carry none.
func graphNodeProblems(s sourcetest.Statement) []string {
	lower := strings.ToLower(s.SQL)
	if !regexp.MustCompile(`\b(?:insert\s+into|update|delete\s+from)\s+(?:public\.)?graph_nodes\b`).MatchString(lower) {
		return nil
	}
	if regexp.MustCompile(`\bdelete\s+from\s+(?:public\.)?graph_nodes\b`).MatchString(lower) {
		return []string{s.Site() + ": deletes graph_nodes"}
	}
	columns := changedColumns(lower)["graph_nodes"]
	if columns["kind"] || columns["id"] {
		return []string{s.Site() + ": changes graph node identity"}
	}
	if strings.Contains(s.Path, "/migrations/") {
		if changedColumns(lower)["graph_nodes"]["project_key"] || strings.Contains(lower, "insert into graph_nodes") && strings.Contains(lower, "project_key") {
			return []string{s.Site() + ": a migration writes graph_nodes.project_key; only schema nodes with no project are reviewed"}
		}
		return nil
	}
	if !strings.Contains(s.Path, "/graphstore/") {
		return []string{s.Site() + ": graph_nodes writer outside graphstore is not reviewed"}
	}
	reviewed := map[string]string{
		"internal/dispatch/graphstore/arms.go nodeArm":                          "node INSERT arm; generated caused and uncaused forms are checked below",
		"internal/dispatch/graphstore/write.go queueNodes":                      "node insert and null-to-project fill; its ordered batch is checked below",
		"internal/dispatch/graphstore/scope.go FillScopes":                      "null-scope fill; its lock and repair are checked below",
		"internal/dispatch/graphstore/write.go queueAppendStatement":            "source_event only, never a copied dependency",
		"internal/dispatch/graphstore/project_repair.go blockNodeProjectRepair": "owner-run item-block copy repair after its owner node's insert/fill",
	}
	if reviewed[s.Site()] == "" {
		return []string{s.Site() + ": unreviewed graph_nodes writer"}
	}
	if columns["project_key"] && !(strings.Contains(lower, "project_key is null") || strings.Contains(lower, "coalesce(graph_nodes.project_key")) {
		return []string{s.Site() + ": cannot classify project fill as null-to-project"}
	}
	if columns["parties"] && !(strings.Contains(lower, "coalesce(graph_nodes.parties") || strings.Contains(lower, "coalesce(incoming.parties, graph_nodes.parties)") || strings.Contains(lower, "graph_nodes.parties is null")) {
		return []string{s.Site() + ": cannot classify parties update"}
	}
	return nil
}
func everyGraphNodesWriteKeepsItsTuplesCopies(t *testing.T, _ *ruleProjectInventory) {
	projectControl(t, "deletesGraphNode", graphNodeProblems)
	projectControl(t, "insertsProjectNode", graphNodeProblems)
	projectControl(t, "movesGraphProject", graphNodeProblems)
	for statement := range projectStatements(t, true) {
		reportProjectProblems(t, graphNodeProblems(statement))
	}
	graph := copyLockGraph(t)
	for _, name := range []string{"graphstore.queueNodes", "graphstore.FillScopes"} {
		fn := graph.named[name]
		if fn == nil {
			t.Errorf("reviewed graph node writer %s is missing", name)
			continue
		}
		reportProjectProblems(t, graphNodeBatchProblems(name, graphNodeBatchSQL(graph, fn, map[*lockFunction]bool{})))
	}
	control := parseRuleProjectFixture(t, "graphstore_control.go.txt")
	for _, decl := range control.File.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
			sourcetest.RequireControl(t, "project fill without tuple repair", graphNodeBatchProblems(fn.Name.Name, sourcetest.SQLStatementsIn(fn.Body, "graphstore", nil)))
		}
	}
	who := model.Actor{Kind: "user", ID: "alice"}
	node := graphstore.IssueNode("COPY-1", "COPY", who, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	arms, _, err := graphstore.WriteArms(1, []graphstore.Node{node}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	reportProjectProblems(t, graphNodeArmProblems("WriteArms", arms))
	arms, _, _, err = graphstore.WriteArmsUncaused(1, []graphstore.Node{node}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	reportProjectProblems(t, graphNodeArmProblems("WriteArmsUncaused", arms))
}

func graphNodeBatchSQL(graph *lockGraph, fn *lockFunction, active map[*lockFunction]bool) []string {
	if active[fn] {
		return nil
	}
	active[fn] = true
	defer delete(active, fn)
	type event struct {
		position int
		sql      string
	}
	var events []event
	sourcetest.VisitSQLExpressions(fn.body, fn.pkg, graph.constants, func(expression ast.Expr, sql string) {
		if strings.Contains(sql, "graph_nodes") || strings.Contains(sql, "graph_tuples") || strings.Contains(sql, "dispatch_rule_project_writing") {
			events = append(events, event{int(expression.Pos()), sql})
		}
	})
	for _, call := range ownCalls(fn) {
		for _, callee := range graph.callees(call) {
			if callee.pkg == "graphstore" && callee != fn && !strings.HasPrefix(callee.name, "the function literal") {
				for _, sql := range graphNodeBatchSQL(graph, callee, active) {
					events = append(events, event{int(call.Pos()), sql})
				}
			}
		}
	}
	slices.SortStableFunc(events, func(a, b event) int { return a.position - b.position })
	sql := make([]string, len(events))
	for index, event := range events {
		sql[index] = event.sql
	}
	return sql
}
func graphNodeBatchProblems(name string, statements []string) []string {
	var problems []string
	for index, sql := range statements {
		columns := changedColumns(sql)["graph_nodes"]
		fill := columns["project_key"]
		insert := strings.Contains(sql, "insert into graph_nodes") && strings.Contains(sql, "project_key")
		if !fill && !insert {
			continue
		}
		if fill {
			locked := false
			for _, before := range statements[:index] {
				if strings.Contains(before, "graph_nodes") && regexp.MustCompile(`\bfor update\b`).MatchString(before) && strings.Contains(before, "order by") {
					locked = true
				}
			}
			if !locked {
				problems = append(problems, name+": project fill has no ordered FOR UPDATE of its nodes before it (T2)")
			}
		}
		repaired := false
		for _, after := range statements[index:] {
			if graphstoreRepair.MatchString(after) && explicitCopyColumn.MatchString(after) {
				repaired = true
			}
		}
		if !repaired {
			problems = append(problems, name+": graph_nodes insert/fill has no later tuple-copy UPDATE in its batch (T2)")
		}
	}
	return problems
}
func graphNodeArmProblems(name, arms string) []string {
	tree, err := sourcetest.ParseSQL("with " + arms + " select 1")
	if err != nil {
		return []string{name + ": generated arms do not parse: " + err.Error()}
	}
	found := false
	for _, write := range sourcetest.Writes(tree) {
		if write.Table == "graph_tuples" && write.Kind == "update" {
			found = true
			for _, column := range write.Columns {
				if !sourcetest.CopyColumns[column] {
					return []string{name + ": tuple repair writes base column " + column}
				}
			}
		}
	}
	if !found {
		return []string{name + ": project-bearing node arm has no tuple-copy repair arm (T2)"}
	}
	return nil
}

// The clear inventory derives its table set from the removal's actual statements. The inter-
// procedural proof below starts at all transaction roots, not just the HTTP routes.
func everyWriterOfAClearedTableHoldsTheOwnerOrRoomLock(t *testing.T, i *ruleProjectInventory) {
	tables := map[string]bool{}
	for _, clear := range artifactRemovalClears(model.Artifact{}) {
		for _, m := range projectDelete.FindAllStringSubmatch(clear.statement, -1) {
			tables[m[1]] = true
		}
	}
	for s := range projectStatements(t, false) {
		if s.Path == "internal/dispatch/refs/documents.go" && s.Function == "ForgetDocument" {
			for _, m := range projectDelete.FindAllStringSubmatch(s.SQL, -1) {
				tables[m[1]] = true
			}
		}
	}
	for _, table := range []string{"doc_compaction_owed", "refs_grammar_owed", "refs_forms_owed", "reference_excerpt_backoff"} {
		delete(tables, table)
	} // no RLS or lookup, hence no artifact lock
	fixture := parseRuleProjectFixture(t, "cleared_writer_control.go.txt")
	sourcetest.RequireControl(t, "FillDocumentSearch without room locks", clearedWriterProblems([]sourcetest.Source{fixture}, nil, tables))
	reportProjectProblems(t, clearedWriterProblems(sourceFacts(t).sources, sourceFacts(t).constants, tables, copyLockGraph(t)))
	_ = i
}

type clearedLockState struct{ held, live bool }
type clearedLockKey struct {
	fn   *lockFunction
	held bool
}
type clearedLockWalk struct {
	graph     *lockGraph
	constants map[string]string
	tables    map[string]bool
	named     map[string][]*lockFunction
	active    map[clearedLockKey]bool
	done      map[clearedLockKey]bool
	result    map[clearedLockKey]bool
	problems  []string
	stack     []string
}

func clearedWriterProblems(sources []sourcetest.Source, constants map[string]string, tables map[string]bool, graphs ...*lockGraph) []string {
	w := &clearedLockWalk{constants: constants, tables: tables, named: map[string][]*lockFunction{}, active: map[clearedLockKey]bool{}, done: map[clearedLockKey]bool{}, result: map[clearedLockKey]bool{}}
	var functions []*lockFunction
	if len(graphs) > 0 {
		w.graph = graphs[0]
		functions = w.graph.functions
	} else {
		for _, source := range sources {
			for _, decl := range source.File.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
					functions = append(functions, &lockFunction{name: source.File.Name.Name + "." + sourcetest.FunctionName(fn), pkg: source.File.Name.Name, body: fn.Body, source: source})
				}
			}
		}
	}
	called := map[*lockFunction]bool{}
	for _, fn := range functions {
		leaf := fn.name[strings.LastIndex(fn.name, ".")+1:]
		w.named[leaf] = append(w.named[leaf], fn)
	}
	for _, fn := range functions {
		for _, call := range ownCalls(fn) {
			for _, callee := range w.callees(call) {
				called[callee] = true
			}
		}
	}
	for _, fn := range functions {
		root := !called[fn]
		for _, call := range ownCalls(fn) {
			switch functionLeaf(call.Fun) {
			case "Begin", "BeginTx", "BeginFunc", "BeginTxFunc", "RetryDeadlock":
				root = true
			}
		}
		if root {
			w.function(fn, false)
		}
	}
	return w.problems
}
func (w *clearedLockWalk) callees(call *ast.CallExpr) []*lockFunction {
	if w.graph != nil {
		return w.graph.calleesAndPassed(call)
	}
	return w.named[functionLeaf(call.Fun)]
}
func (w *clearedLockWalk) function(fn *lockFunction, held bool) bool {
	key := clearedLockKey{fn, held}
	if w.done[key] {
		return w.result[key]
	}
	if w.active[key] {
		return held
	}
	w.active[key] = true
	w.stack = append(w.stack, fn.name)
	var returns []bool
	out := w.statements(fn, fn.body.List, clearedLockState{held: held, live: true}, &returns)
	if out.live {
		returns = append(returns, out.held)
	}
	after := len(returns) > 0
	for _, state := range returns {
		after = after && state
	}
	w.stack = w.stack[:len(w.stack)-1]
	delete(w.active, key)
	w.done[key] = true
	w.result[key] = after
	return after
}
func joinClearedLocks(a, b clearedLockState) clearedLockState {
	if !a.live {
		return b
	}
	if !b.live {
		return a
	}
	return clearedLockState{held: a.held && b.held, live: true}
}
func (w *clearedLockWalk) statements(fn *lockFunction, list []ast.Stmt, state clearedLockState, returns *[]bool) clearedLockState {
	for _, statement := range list {
		if !state.live {
			break
		}
		state = w.statement(fn, statement, state, returns)
	}
	return state
}
func (w *clearedLockWalk) statement(fn *lockFunction, node ast.Stmt, state clearedLockState, returns *[]bool) clearedLockState {
	switch s := node.(type) {
	case *ast.ReturnStmt:
		for _, value := range s.Results {
			state.held = w.expression(fn, value, state.held)
		}
		// An explicit error return does not continue the caller's successful write path.
		success := len(s.Results) == 0
		if len(s.Results) > 0 {
			last := s.Results[len(s.Results)-1]
			if id, ok := last.(*ast.Ident); ok && id.Name == "nil" {
				success = true
			}
			if call, ok := last.(*ast.CallExpr); ok && functionLeaf(call.Fun) != "Errorf" && functionLeaf(call.Fun) != "New" {
				success = true
			}
		}
		if success {
			*returns = append(*returns, state.held)
		}
		state.live = false
	case *ast.BlockStmt:
		return w.statements(fn, s.List, state, returns)
	case *ast.IfStmt:
		if s.Init != nil {
			state = w.statement(fn, s.Init, state, returns)
		}
		state.held = w.expression(fn, s.Cond, state.held)
		yes := w.statements(fn, s.Body.List, state, returns)
		no := state
		if s.Else != nil {
			no = w.statement(fn, s.Else, state, returns)
		}
		return joinClearedLocks(yes, no)
	case *ast.RangeStmt:
		state.held = w.expression(fn, s.X, state.held)
		body := w.statements(fn, s.Body.List, state, returns)
		// A batch locks every id it writes; with no id the later upsert writes no row.
		// TestFillDocumentSearchLocksEachRoomBeforeItWrites separately drives that identity.
		if body.live && body.held {
			state.held = true
		}
	case *ast.ForStmt:
		if s.Init != nil {
			state = w.statement(fn, s.Init, state, returns)
		}
		state.held = w.expression(fn, s.Cond, state.held)
		w.statements(fn, s.Body.List, state, returns)
	case *ast.SwitchStmt:
		if s.Init != nil {
			state = w.statement(fn, s.Init, state, returns)
		}
		state.held = w.expression(fn, s.Tag, state.held)
		var joined clearedLockState
		exhaustive := false
		for _, item := range s.Body.List {
			clause := item.(*ast.CaseClause)
			if clause.List == nil {
				exhaustive = true
			}
			joined = joinClearedLocks(joined, w.statements(fn, clause.Body, state, returns))
		}
		if !exhaustive {
			joined = joinClearedLocks(joined, state)
		}
		return joined
	case *ast.DeferStmt, *ast.GoStmt:
		// A deferred rollback releases, never acquires, the lock needed before a write.
	default:
		state.held = w.expression(fn, node, state.held)
	}
	return state
}
func (w *clearedLockWalk) expression(fn *lockFunction, node ast.Node, held bool) bool {
	if node == nil {
		return held
	}
	ast.Inspect(node, func(n ast.Node) bool {
		if _, ok := n.(*ast.FuncLit); ok {
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
			held = w.expression(fn, selector.X, held)
		}
		for _, arg := range call.Args {
			held = w.expression(fn, arg, held)
		}
		name := functionLeaf(call.Fun)
		if w.graph != nil {
			if resolved := calledFunctionName(w.graph, call); resolved != "" {
				name = resolved
			}
		}
		switch name {
		case "api.server.queueFileVersion":
			// Only the file/image branch calls this writer; artifactRowIsUntouched
			// refuses those kinds before removal can delete their versions.
			return false
		case "refs.readSourceUnderOwner":
			// The unlocked branch is a direct message. Its refs have from_kind
			// message, never the artifact source ForgetDocument clears.
			held = true
			return false
		}
		switch name {
		// lockedOwnerRead returns the reader an owner check calls at once, which takes the owner's
		// lock before its read (store.LockOwnerAndRead, api/owner.go): the lock is held from the
		// check on, though the graph cannot follow a call through the returned function value.
		// joinLiveWrite takes the document owner's lock (lockArtifactOwner) before the writer slot,
		// or returns the write this transaction already joined, which took it (docs/livewrite.go:269).
		// The graph does not resolve a call through the docs.API interface: its ReplaceText takes the
		// live document's owner lock through applyLive (docs.Service.ReplaceText); its SeedText
		// writes a document the calling transaction created, which no other transaction, the
		// removal's included, can read before it commits (docs.WriteDocumentText's created).
		case "store.LockOwner", "store.LockOwners", "store.LockOwnersShared", "store.TryLockOwners", "store.LockOwnerAndRead", "api.lockedOwnerRead", "docs.Service.joinLiveWrite", "docs.API.ReplaceText", "docs.API.SeedText", "docs.LockDocumentRoom", "docs.lockDocumentRoom", "store.lockDocumentSearchRooms":
			held = true
			return false
		}
		for _, arg := range call.Args {
			sql, known := sourcetest.LiteralText(arg, fn.pkg, w.constants)
			if !known {
				continue
			}
			sql = strings.ToLower(sql)
			for table := range w.tables {
				insert := regexp.MustCompile(`\binsert\s+into\s+(?:public\.)?` + regexp.QuoteMeta(table) + `\s*\(`).MatchString(sql)
				move := changedColumns(sql)[table]["artifact_id"]
				if table == "search_term_queue" && !strings.Contains(sql, "artifact_id") {
					insert = false
				}
				if (insert || move) && !held {
					w.problems = append(w.problems, ruleProjectPath(fn.source.Path)+" "+fn.name+": "+table+" writer runs before an owner or room lock on the path "+strings.Join(w.stack, " > "))
				}
			}
		}
		leaf := functionLeaf(call.Fun)
		transaction := leaf == "Begin" || leaf == "BeginTx" || leaf == "BeginFunc" || leaf == "BeginTxFunc" || leaf == "RetryDeadlock"
		before := held
		if transaction {
			held = false
		}
		for _, callee := range w.callees(call) {
			// The beginning helper returns its transaction with the locks its read acquired;
			// a callback-taking transaction helper commits them before it returns.
			held = w.function(callee, held) || held
		}
		if transaction && (leaf == "BeginFunc" || leaf == "BeginTxFunc" || leaf == "RetryDeadlock") {
			held = before
		}
		return false
	})
	return held
}

// R4 fixture dispositions are keyed by declaration, not line number. Every use is inventoried;
// the reason states the concrete old state the fixture reconstructs.
var removedProjectFixtureReasons = map[string]string{
	"internal/dispatch/graphcensus/backfill_projects_test.go TestTheBackfillGivesEveryRowItsNodeAndProject":        "delete ask node: state before graph backfill",
	"internal/dispatch/graphcensus/projects_races_test.go TestAStaleCommentBatchDoesNotRestoreARemovedComment":     "delete comment node: stale batch's removed source",
	"internal/dispatch/graphcensus/sizing_test.go seededDrives":                                                    "clear comment nodes' project: pre-fill state",
	"internal/dispatch/docs/graph_backfill_census_test.go takeTheStoreOff":                                         "delete block nodes: pre-store census state",
	"internal/dispatch/docs/graph_edges_cutover_test.go unwriteTheStoreOfADocument":                                "delete block nodes: pre-cutover state",
	"internal/dispatch/api/block_references_test.go putBlocksBeforeTheStore":                                       "delete block nodes: pre-store references",
	"internal/dispatch/refs/block_parent_test.go unwriteTheStore":                                                  "delete block nodes: pre-store parent projection",
	"internal/dispatch/api/object_node_removal_test.go TestARemovalOfADocumentWithNoNodeDatesTheNodeAtItsCreation": "delete artifact node: pre-store document",
	"cmd/dispatch/read_cost_test.go readCostTakeTheStoreOff":                                                       "delete project-bearing block/comment nodes: pre-store cost corpus",
}
var safeProjectFixtureReasons = map[string]string{
	"internal/dispatch/pmdoc/schemanodes/atomic_schema_test.go": "supertag and attribute schema nodes hold no project",
	"internal/dispatch/graphstore/append_only_test.go":          "SQL scanner controls, never executed",
	"internal/pgmigrate/scan_test.go":                           "SQL scanner controls, never executed",
}

func removesProjectNode(sql string) bool {
	sql = strings.ToLower(strings.TrimSpace(sql))
	if !strings.Contains(sql, "graph_nodes") || !sourcetest.SQLStart.MatchString(sql) {
		return false
	}
	if regexp.MustCompile(`(?i)\bdelete\s+from\s+(?:public\.)?graph_nodes\b|\btruncate\b[^;]*\bgraph_nodes\b`).MatchString(sql) {
		return true
	}
	columns := changedColumns(sql)["graph_nodes"]
	return columns["project_key"] || columns["kind"] || columns["id"]
}
func fixtureRemovalProblems(sources []sourcetest.Source, constants map[string]string) []string {
	var p []string
	for _, source := range sources {
		path := ruleProjectPath(source.Path)
		for _, decl := range source.File.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			key := path + " " + fn.Name.Name
			offHandles := map[*ast.Object]bool{}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				assignment, ok := n.(*ast.AssignStmt)
				if !ok {
					return true
				}
				for index, rhs := range assignment.Rhs {
					call, ok := rhs.(*ast.CallExpr)
					if !ok || index >= len(assignment.Lhs) {
						continue
					}
					if functionLeaf(call.Fun) != "OpenFrom" && functionLeaf(call.Fun) != "OpenCopiesOff" {
						continue
					}
					if name, ok := assignment.Lhs[index].(*ast.Ident); ok {
						offHandles[name.Obj] = true
					}
				}
				return true
			})
			refusal := map[string]bool{
				"a_graph_node_delete_is_refused":          true,
				"a_graph_node_project_move_is_refused":    true,
				"a_graph_node_identity_change_is_refused": true,
				"a_graph_node_truncate_is_refused":        true,
			}
			var inspect func(ast.Node, bool, string)
			inspect = func(node ast.Node, off bool, subtest string) {
				ast.Inspect(node, func(n ast.Node) bool {
					if call, ok := n.(*ast.CallExpr); ok {
						receiver := call.Fun
						for {
							selector, ok := receiver.(*ast.SelectorExpr)
							if !ok {
								break
							}
							receiver = selector.X
						}
						if name, ok := receiver.(*ast.Ident); ok && name.Obj != nil && offHandles[name.Obj] {
							for _, argument := range call.Args {
								inspect(argument, true, subtest)
							}
							return false
						}
						switch functionLeaf(call.Fun) {
						case "WithCopiesOff":
							if removedProjectFixtureReasons[key] == "" {
								p = append(p, key+": WithCopiesOff has no listed R4 fixture reason")
							}
							for _, arg := range call.Args {
								if lit, ok := arg.(*ast.FuncLit); ok {
									inspect(lit.Body, true, subtest)
								}
							}
							return false
						case "Run":
							if len(call.Args) == 2 {
								name, known := sourcetest.LiteralText(call.Args[0], source.File.Name.Name, constants)
								if callback, ok := call.Args[1].(*ast.FuncLit); known && ok {
									inspect(callback.Body, off, name)
									return false
								}
							}
						}
					}
					expression, ok := n.(ast.Expr)
					if !ok {
						return true
					}
					sql, known := sourcetest.LiteralText(expression, source.File.Name.Name, constants)
					if !known {
						return true
					}
					if removesProjectNode(sql) && !off && !refusal[subtest] && safeProjectFixtureReasons[path] == "" {
						p = append(p, key+"/"+subtest+": removes or moves a graph node outside storetest.WithCopiesOff: "+sql)
					}
					return false
				})
			}
			inspect(fn.Body, false, "")
		}
	}
	return p
}
func everyFixtureThatRemovesAProjectNodeTurnsTheCopiesOff(t *testing.T, _ *ruleProjectInventory) {
	fixture := parseRuleProjectFixture(t, "fixture_node_control.go.txt")
	sourcetest.RequireControl(t, "bare graph-node delete on storetest.Open", fixtureRemovalProblems([]sourcetest.Source{fixture}, nil))
	sourcetest.VisitTestSources(t, sourcetest.ModuleRoot, func(source sourcetest.Source) {
		constants, err := sourcetest.StringConstants([]sourcetest.Source{source})
		if err != nil {
			t.Fatal(err)
		}
		reportProjectProblems(t, fixtureRemovalProblems([]sourcetest.Source{source}, constants))
	})
}

// Earlier-build registrations intentionally omit the new column, exactly as that binary writes.
// A row of this/later build and a parameterized fleet helper must name it.
var earlierRegistrationReasons = map[string]string{
	"cmd/dispatch/processes_test.go registerOtherBuild":                                                                        "all four callers register earlierBuildStamp or baseCommit, never this build",
	"internal/dispatch/api/owner_lock_fleet_test.go registerEarlierBuildProcess":                                               "the helper registers 'a process of an earlier build'",
	"internal/dispatch/api/owner_lock_fleet_test.go earlierBuildArrivals":                                                      "the earlier build's boot sends its publish and registration without fleet columns",
	"internal/dispatch/docs/block_index_fence_test.go registerEarlierBuildProcess":                                             "the helper registers 'a process of the release before'",
	"internal/dispatch/docs/refs_forms_drain_test.go raceAnotherBlockIndex":                                                    "the race registers 'a process of an earlier build'",
	"internal/dispatch/legion/intake_test.go TestNoStartingPointIsTakenWhileAnEarlierBuildIsInTheFleet":                        "the row is 'the build before this one', with no Legion state intake",
	"internal/dispatch/store/ownerlock_fleet_mark_test.go TestTheMigrationMarksAnEarlierBuildThatPublishedBeforeIt":            "the fixture publishes 'as an earlier build' before the gate migration",
	"internal/dispatch/store/ownerlock_fleet_test.go publishAsAnEarlierBuild":                                                  "the helper writes the earlier build's dashboard publish",
	"internal/dispatch/store/ownerlock_fleet_test.go earlierBuildArrivals":                                                     "each statement is the arrival of an earlier build",
	"internal/dispatch/processes/processes_test.go TestARowAtTheDefaultsPredatesTheFleetColumns":                               "a build that predates the fleet columns writes this row",
	"internal/dispatch/processes/processes_test.go TestEarlierLegionIntakeCountsARowOfAnEarlierBuildUntilItIsPruned":           "the test counts an earlier build's row at the intake default",
	"internal/dispatch/processes/processes_test.go TestExcerptsOwedByRowIsTrueOnlyWhileAProcessOfABuildBeforeTheOwedRowIsLive": "a process before the excerpt owed row is an earlier build",
	"internal/dispatch/docs/excerpt_writes_test.go registerProcessOwingExcerptsByRow":                                          "the helper explicitly registers 'the release before the owed row'",
	"internal/dispatch/api/roll_window_approval_test.go whileTheReleaseBeforeServes":                                           "the helper registers the-release-before",
}

func earlierRegistrationReason(s sourcetest.Statement) string {
	holder := s.Function
	if holder == "" {
		holder = s.Value
	}
	key := ruleProjectPath(s.Path) + " " + holder
	if reason := earlierRegistrationReasons[key]; reason != "" {
		return reason
	}
	switch key {
	case "cmd/dispatch/main_test.go TestBackfillFilesRefusesWhileAProcessWithoutABucketIsLive":
		if strings.Contains(s.SQL, "'older0commit'") {
			return "the row 'predates the fleet columns', unlike this build's bucketless row"
		}
	case "internal/dispatch/api/files_test.go TestAnUploadBesideABucketlessProcessKeepsItsBytesInTheRow":
		if !strings.Contains(s.SQL, "schema_version") {
			return "the row is the case 'process that predates the fleet columns'"
		}
	case "internal/dispatch/docs/ask_roll_window_test.go TestTheFleetGuardReadsAnotherBuildByTheSchemaVersionTheProcessesRegister":
		if !strings.Contains(s.SQL, "schema_version") {
			return "the process before the schema fleet columns registers no version"
		}
	case "internal/dispatch/store/ownerlock_fleet_test.go registerFleetProcess":
		if !strings.Contains(s.SQL, "owner_lock_protocol") {
			return "the protocol-zero branch is the earlier build; the other branch must take a writer parameter"
		}
	case "internal/dispatch/api/rule_project_test.go nothingOfOursWaitsWhileWritingIsOff":
		return "P13's switch drives deliberately register an earlier writer with copies off"
	}
	return ""
}

func registrationProblems(statements []sourcetest.Statement) []string {
	var p []string
	for _, s := range statements {
		if !regexp.MustCompile(`(?i)\binsert\s+into\s+(?:public\.)?(?:server_processes|dashboard_builds)\s*\(`).MatchString(s.SQL) {
			continue
		}
		if strings.Contains(s.SQL, "rule_project_writer") {
			continue
		}
		path := ruleProjectPath(s.Path)
		holder := s.Function
		if holder == "" {
			holder = s.Value
		}
		key := path + " " + holder
		if earlierRegistrationReason(s) != "" {
			continue
		}
		p = append(p, key+": registration omits rule_project_writer; list an earlier-build row with the test's reason or name this build's writer")
	}
	return p
}
func everyFixtureRegistrationNamesItsWriter(t *testing.T, _ *ruleProjectInventory) {
	fixture := parseRuleProjectFixture(t, "fixture_registration_control.go.txt")
	sourcetest.RequireControl(t, "this build's registration without its writer", registrationProblems(sourcetest.GoStatements([]sourcetest.Source{fixture}, nil)))
	sourcetest.VisitTestSources(t, sourcetest.ModuleRoot, func(source sourcetest.Source) {
		constants, err := sourcetest.StringConstants([]sourcetest.Source{source})
		if err != nil {
			t.Fatal(err)
		}
		reportProjectProblems(t, registrationProblems(sourcetest.GoStatements([]sourcetest.Source{source}, constants)))
	})
}

// T6 registers its real comparison drives here. A nil entry is no drive. Existing GET write
// drives are included, but their requests still run in T6's four-phase comparison.
var copiedProjectWriteDrives = map[string]func(*testing.T){}
var copiedProjectNoWriteReasons = map[string]string{}

func writeRouteProblems(mounted []string, drives map[string]bool, reasons map[string]string) []string {
	var p []string
	for _, route := range mounted {
		if !drives[route] && reasons[route] == "" {
			p = append(p, route+": no copied-project write drive or reviewed no-class-write reason")
		}
	}
	return p
}
func TestCopiedProjectsAnswerAsTheRowRules(t *testing.T) {
	testRuleProjectEndToEndAnswers(t)
	testRuleProjectMixedAnswers(t)
	testRuleProjectOwnerAnswers(t)
	t.Run("a_removal_leaves_the_bases_rows", testCopiedProjectRemovalRows)
	t.Run("a_recompute_route_sends_the_bases_statements", priorityProjectRecomputeRouteStatements)
	t.Run("every_write_route_has_a_drive", func(t *testing.T) {
		served := &server{}
		var mounted []string
		for _, route := range served.routes() {
			mounted = append(mounted, route.Method+" "+route.Pattern)
		}
		drives := map[string]bool{}
		for route, drive := range copiedProjectWriteDrives {
			if drive != nil {
				drives[route] = true
			}
		}
		for route := range getWriteDrives {
			drives[route] = true
		}
		control := maps.Clone(drives)
		delete(control, "POST /api/v1/issues/{key}/comments")
		sourcetest.RequireControl(t, "comment POST drive removed", writeRouteProblems([]string{"POST /api/v1/issues/{key}/comments"}, control, nil))
		reportProjectProblems(t, writeRouteProblems(mounted, drives, copiedProjectNoWriteReasons))
	})
}
