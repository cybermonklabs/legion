//go:build !race

package api

//ci:reads packages/envoy/**/*.go `packages/envoy/internal/dispatch/sourcetest/source.go#ScanModuleSources` and `packages/envoy/internal/dispatch/sourcetest/sql.go#TestSources` read production statements and fixture writers for these inventories
//ci:reads packages/envoy/**/*.sql `packages/envoy/internal/dispatch/sourcetest/sql.go#SQLFiles` reads statements outside Go, including migrations where a rule names them

import (
	"context"
	"errors"
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"iter"
	"maps"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	pg "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	"github.com/sjawhar/envoy/internal/dispatch/sourcetest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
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
	constants, err := sourcetest.StringConstants(sources, map[string]string{
		"model.DeliveryClaimLapseInterval": model.DeliveryClaimLapseInterval,
	})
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
		"no_request_statement_reads_a_copy":                                  noRequestStatementReadsACopy,
		"no_statement_requests_nowait":                                       noStatementRequestsNowait,
		"no_statement_skips_a_locked_source":                                 noStatementSkipsALockedSource,
		"every_lock_timeout_writer_is_listed":                                everyLockTimeoutWriterIsListed,
		"every_document_search_and_mark_writer_holds_the_owner_or_room_lock": everyDocumentSearchAndMarkWriterHoldsTheOwnerOrRoomLock,
		"no_statement_deletes_a_document":                                    noStatementDeletesADocument,
		"every_child_is_written_apart_from_its_source":                       everyChildIsWrittenApartFromItsSource,
		"every_table_without_a_producer_is_listed":                           everyTableWithoutAProducerIsListed,
		"every_multi_row_write_of_a_cascade_table_is_ordered":                everyMultiRowWriteOfACascadeTableIsOrdered,
		"every_walk_key_update_is_named":                                     everyWalkKeyUpdateIsNamed,
		"no_statement_deletes_an_issue_or_moves_its_project":                 noStatementDeletesAnIssueOrMovesItsProject,
		"no_statement_updates_a_post":                                        noStatementUpdatesAPost,
		"no_write_truncates_a_source":                                        noWriteTruncatesASource,
		"every_write_runs_at_read_committed":                                 everyWriteRunsAtReadCommitted,
		"every_arm_call_is_reviewed":                                         everyArmCallIsReviewed,
		"every_block_delete_retries_a_deadlock":                              everyBlockDeleteRetriesADeadlock,
		"no_statement_changes_a_documents_address":                           noStatementChangesADocumentsAddress,
		"every_graph_nodes_write_keeps_its_tuples_copies":                    everyGraphNodesWriteKeepsItsTuplesCopies,
		"every_fixture_that_removes_a_project_node_turns_the_copies_off":     everyFixtureThatRemovesAProjectNodeTurnsTheCopiesOff,
		"every_fixture_registration_names_its_writer":                        everyFixtureRegistrationNamesItsWriter,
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
	"infra/aws/secretsbroker_bootstrap.sql":                                                                          "5s: the secrets broker's role bootstrap, not a Dispatch database writer",
	"internal/cipher/enroll/serving.go Beat":                                                                         "the secrets broker's heartbeat bounds its waits on its own tables",
	"internal/cipher/requests/machine_state.go approvalLanded":                                                       "the broker's wait for a landed approval, bounded at half the run's time left (landedWait)",
	"internal/dispatch/api/artifact_removal.go deleteArtifactAs":                                                     "5s: bounds the delete after the owner's lock (the base's deleteArtifactAs contract)",
	"internal/dispatch/api/search.go embeddingProjectKeysFilled":                                                     "200ms: the progress row is no lookup source",
	"internal/dispatch/docs/service.go lockSettlementCursor":                                                         "100ms: a settlement's wait for the room's cursor, short against ShutdownDrainBudget",
	"internal/dispatch/store/storetest/server_template.go waitForBuildLock":                                          "test support bounds the template build-lock wait by the test's end, at most lockTimeoutMax, then resets it",
	"internal/dispatch/textversions/fill.go batch":                                                                   "5s: the text-version fill's own cursor and plain reads (batchBoundsQuery)",
	"internal/dispatch/textversions/restore.go restoreTx":                                                            "1s: sweepBoundsQuery bounds the keyword restore's own cursor-row wait",
	"internal/dispatch/textversions/specvectors.go sweep":                                                            "1s: sweepBoundsQuery bounds the keyword sweep's own cursor-row wait",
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
	return projectStatementSites(s, users)
}

func projectStatementSites(s sourcetest.Statement, users map[string][]string) []string {
	if s.Function == "" && s.Value != "" {
		var sites []string
		for _, name := range strings.Split(s.Value, ", ") {
			functions := users[filepath.ToSlash(filepath.Dir(s.Path))+" "+name]
			if len(functions) == 0 {
				return []string{s.Site()}
			}
			sites = append(sites, functions...)
		}
		slices.Sort(sites)
		return slices.Compact(sites)
	}
	return []string{s.Site()}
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
	users := constantUsers(t, names, sourceFacts(t).sources)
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
	if reviewed, problems := goingNodeSkipSourceProblems(s); reviewed {
		return problems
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
					problems = append(problems, s.Site()+": source skip conflicts with a lookup's above-READ-COMMITTED FOR SHARE hold on "+table+" outside the reviewed owner/going try-lock consumers")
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
func requestSQLConstants(t *testing.T, graph *lockGraph, sourceBuilders ...map[string]sourcetest.StringBuilder) map[string]string {
	t.Helper()
	builders0 := map[string]func() string{
		"access.VisibleProjectsSQL": access.VisibleProjectsSQL,
	}
	builders1 := map[string]func(string) string{
		"refs.StoredKindOf":                refs.StoredKindOf,
		"asks.NodeStateOf":                 asks.NodeStateOf,
		"asks.NodeAnswerColumn":            asks.NodeAnswerColumn,
		"asks.NodeAnswerTextOf":            asks.NodeAnswerTextOf,
		"store.CastableUUID":               store.CastableUUID,
		"store.CanonicalUUID":              store.CanonicalUUID,
		"store.PersonSignedInSQL":          store.PersonSignedInSQL,
		"store.ClaimedSessionHiddenSQL":    store.ClaimedSessionHiddenSQL,
		"access.ClosedToDeveloperBoxesSQL": access.ClosedToDeveloperBoxesSQL,
		"api.askOpenOf":                    askOpenOf,
	}
	builders2 := map[string]func(string, string) string{
		"refs.VisibleRow":      refs.VisibleRow,
		"refs.StaleSQL":        refs.StaleSQL,
		"refs.MayBeRefusedRow": refs.MayBeRefusedRow,
	}
	builders3 := map[string]func(string, string, string) string{
		"refs.VisibleKind":            refs.VisibleKind,
		"refs.VisibleKindRow":         refs.VisibleKindRow,
		"store.PersonSeesProjectSQL":  store.PersonSeesProjectSQL,
		"graphstore.CurrentTupleRead": graphstore.CurrentTupleRead,
	}
	for _, into := range sourceBuilders {
		bind := func(name string, resolve func(...string) string) {
			if err := sourcetest.BindStringBuilder(into, name, resolve); err != nil {
				t.Fatal(err)
			}
		}
		for name, build := range builders0 {
			bind(name, func(...string) string { return build() })
		}
		for name, build := range builders1 {
			bind(name, func(args ...string) string { return build(args[0]) })
		}
		for name, build := range builders2 {
			bind(name, func(args ...string) string { return build(args[0], args[1]) })
		}
		for name, build := range builders3 {
			bind(name, func(args ...string) string { return build(args[0], args[1], args[2]) })
		}
	}
	// These are the executable alternatives selected by readPriorities and issue listings,
	// including every fast-path inherited read; expanding only literals loses predicates and joins.
	seeds := map[string]string{
		"api.priorityReadWalkQuery":          priorityReadWalkQuery,
		"api.prioritySummaryWalkQuery":       prioritySummaryWalkQuery,
		"api.priorityReadIssuesQuery":        priorityReadIssuesQuery,
		"api.prioritySummaryIssuesQuery":     prioritySummaryIssuesQuery,
		"api.priorityReadQuery":              priorityReadQuery,
		"api.prioritySummaryQuery":           prioritySummaryQuery,
		"api.priorityReadProjectsQuery":      priorityReadProjectsQuery,
		"api.prioritySummaryProjectsQuery":   prioritySummaryProjectsQuery,
		"api.listIssuesQueryAtCut":           listIssuesQueryAtCut,
		"api.listIssuesPageQueryAtCut":       listIssuesPageQueryAtCut,
		"api.issueAdvancesTermsStored":       issueAdvancesTermsStored,
		"api.issueAdvancesFilterTermsStored": issueAdvancesFilterTermsStored,
		"model.DeliveryClaimLapseInterval":   model.DeliveryClaimLapseInterval,
		"refs.IssuePriorityTerms":            refs.IssuePriorityTerms,
		"refs.IssuePriorityJoin":             refs.IssuePriorityJoin,
		"api.goingRunStateOf":                goingRunStateOf,
		"api.searchBM25ReadPlanSettings":     searchBM25ReadPlanSettings,
		"api.searchBM25ReadPlanReset":        searchBM25ReadPlanReset,
		"api.issueRowsStatement":             issueRowsStatement,
		"api.eventAdvancesAtEvents":          eventAdvancesAtEvents,
		"api.relatedOtherProjectsSQL":        relatedOtherProjectsSQL,
		"api.personPageShownQuery":           personPageShownQuery,
		"api.personNodesQuery":               personNodesQuery,
		"api.lensesOnNodeQuery":              lensesOnNodeQuery,
		"api.lensesByIDQuery":                lensesByIDQuery,
		"api.lensFindingsQuery":              lensFindingsQuery,
		"api.treeIssuesQuery":                treeIssuesQuery,
		"api.aliasedVerificationRole":        aliasedVerificationRole,
		"api.aliasedPlanRole":                aliasedPlanRole,
		"api.verificationRolePredicate":      verificationRolePredicate,
		"api.storedGoneQuery":                storedGoneQuery,
		"api.goneNodeUnderIssueQuery":        goneNodeUnderIssueQuery,
		"api.issueProposedQuery":             issueProposedQuery,
		"api.gateReviewsStatement":           gateReviewsStatement,
		"api.gateVersionsStatement":          gateVersionsStatement,
		"asof.AsksWordingUnknownStatement":   asof.AsksWordingUnknownStatement,
		"graphstore.TerminalFrameNamesSQL":   graphstore.TerminalFrameNamesSQL,
	}
	registryKinds := discoverMapLiteralStringKeys(t, graph, "/internal/dispatch/refs/visibility.go", "nodeRegistry")
	if !slices.Equal(registryKinds, refs.VisibilityKinds()) {
		t.Fatalf("source nodeRegistry kinds %v differ from compiled visibility kinds %v", registryKinds, refs.VisibilityKinds())
	}
	bindStringCall := func(pkg, name string, result string, args ...string) {
		call := &ast.CallExpr{Fun: ast.NewIdent(name)}
		for _, arg := range args {
			call.Args = append(call.Args, &ast.BasicLit{Kind: token.STRING, Value: strconv.Quote(arg)})
		}
		seeds[sourcetest.CallKey(pkg, call)] = result
	}
	for _, kind := range registryKinds {
		bindStringCall("refs", "StoredKindOf", refs.StoredKindOf(kind), kind)
	}
	var storedRows, storedParams []string
	for _, source := range graph.sources {
		for _, declared := range source.File.Decls {
			fn, ok := declared.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok || len(call.Args) != 3 {
					return true
				}
				index := -1
				switch calledFunctionName(graph, call) {
				case "refs.visibleStoredKind":
					index = 2
				case "refs.VisibleKindRow":
					if source.File.Name.Name == "refs" && fn.Name.Name == "visibleStoredKind" {
						index = 1
					}
				}
				if index >= 0 {
					if value := graph.info.Types[call.Args[index]].Value; value != nil && value.Kind() == constant.String {
						if index == 1 {
							storedRows = append(storedRows, constant.StringVal(value))
						} else {
							storedParams = append(storedParams, constant.StringVal(value))
						}
					} else {
						t.Errorf("%s: nonconstant stored visibility binding %s", source.Path, types.ExprString(call.Args[index]))
					}
				}
				return true
			})
		}
	}
	if len(storedRows) == 0 || len(storedParams) == 0 {
		t.Fatal("no exact stored visibility row/parameter bindings discovered")
	}
	for _, kind := range registryKinds {
		for _, row := range storedRows {
			for _, param := range storedParams {
				bindStringCall("refs", "VisibleKindRow", refs.VisibleKindRow(kind, row, param), kind, row, param)
			}
		}
	}
	for _, fn := range graph.functions {
		calls := ownCalls(fn)
		slots := 1
		for _, call := range calls {
			if sourcetest.SQLCallName(call, fn.pkg, graph.info) == "refs.queryArgs.param" {
				slots++
			}
		}
		ast.Inspect(fn.body, func(node ast.Node) bool {
			if _, closure := node.(*ast.FuncLit); closure {
				return false
			}
			literal, ok := node.(*ast.CompositeLit)
			if !ok {
				return true
			}
			named, ok := graph.info.TypeOf(literal).(*types.Named)
			if !ok || named.Obj().Pkg() == nil || named.Obj().Pkg().Name() != "refs" || named.Obj().Name() != "queryArgs" {
				return true
			}
			for _, element := range literal.Elts {
				if field, ok := element.(*ast.KeyValueExpr); ok {
					if key, ok := field.Key.(*ast.Ident); ok && key.Name == "values" {
						if values, ok := field.Value.(*ast.CompositeLit); ok {
							slots += len(values.Elts)
						}
					}
				}
			}
			return true
		})
		for _, call := range calls {
			if ident, ok := call.Fun.(*ast.Ident); ok && ident.Name == "append" && call.Ellipsis == token.NoPos && len(call.Args) > 0 {
				if field, ok := call.Args[0].(*ast.SelectorExpr); ok && field.Sel.Name == "values" {
					kind := graph.info.TypeOf(field.X)
					if pointer, ok := kind.(*types.Pointer); ok {
						kind = pointer.Elem()
					}
					if named, ok := kind.(*types.Named); ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Name() == "refs" && named.Obj().Name() == "queryArgs" {
						slots += len(call.Args) - 1
					}
				}
			}
		}
		for _, call := range calls {
			name := sourcetest.SQLCallName(call, fn.pkg, graph.info)
			if (name != "refs.queryArgs.visible" && name != "refs.queryArgs.andVisible") || len(call.Args) != 3 {
				continue
			}
			address := graph.info.Types[call.Args[2]].Value
			if address == nil || address.Kind() != constant.String {
				continue
			}
			kinds := registryKinds
			if value := graph.info.Types[call.Args[1]].Value; value != nil && value.Kind() == constant.String {
				kinds = []string{constant.StringVal(value)}
			}
			for _, kind := range kinds {
				for index := 1; index <= slots; index++ {
					param := "$" + strconv.Itoa(index)
					text := refs.VisibleKind(kind, constant.StringVal(address), param)
					bindStringCall("refs", "VisibleKind", text, kind, constant.StringVal(address), param)
				}
			}
		}
	}
	for _, source := range graph.sources {
		ast.Inspect(source.File, func(node ast.Node) bool {
			if expression, ok := node.(ast.Expr); ok {
				if _, literal := expression.(*ast.BasicLit); !literal {
					if value := graph.info.Types[expression].Value; value != nil && value.Kind() == constant.String {
						seeds[sourcetest.ExpressionKey(source.File.Name.Name, expression)] = constant.StringVal(value)
					}
				}
			}
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			name := calledFunctionName(graph, call)
			if name == "graphstore.BaseAttributeValues" {
				columns := make([][4]string, len(call.Args))
				known := true
				for index, argument := range call.Args {
					literal, ok := argument.(*ast.CompositeLit)
					if !ok || len(literal.Elts) != len(columns[index]) {
						known = false
						break
					}
					for field, expression := range literal.Elts {
						value := graph.info.Types[expression].Value
						if value == nil || value.Kind() != constant.String {
							known = false
							break
						}
						columns[index][field] = constant.StringVal(value)
					}
				}
				if known {
					seeds[sourcetest.CallKey(source.File.Name.Name, call)] = graphstore.BaseAttributeValues(columns...)
				}
				return true
			}
			if name == "strconv.FormatInt" && len(call.Args) == 2 {
				value, base := graph.info.Types[call.Args[0]].Value, graph.info.Types[call.Args[1]].Value
				if value != nil && base != nil {
					number, numberOK := constant.Int64Val(value)
					radix, radixOK := constant.Int64Val(base)
					if numberOK && radixOK && radix >= 2 && radix <= 36 {
						seeds[sourcetest.CallKey(source.File.Name.Name, call)] = strconv.FormatInt(number, int(radix))
					}
				}
				return true
			}
			constStrings := func(args []ast.Expr) ([]string, bool) {
				out := make([]string, len(args))
				for index, arg := range args {
					value := graph.info.Types[arg].Value
					if value == nil || value.Kind() != constant.String {
						return nil, false
					}
					out[index] = constant.StringVal(value)
				}
				return out, true
			}
			switch len(call.Args) {
			case 0:
				if build := builders0[name]; build != nil {
					seeds[sourcetest.CallKey(source.File.Name.Name, call)] = build()
				}
			case 1:
				if name == "strconv.Itoa" {
					if value := graph.info.Types[call.Args[0]].Value; value != nil && value.Kind() == constant.Int {
						seeds[sourcetest.CallKey(source.File.Name.Name, call)] = value.ExactString()
					}
					return true
				}
				if build := builders1[name]; build != nil {
					if args, ok := constStrings(call.Args); ok {
						seeds[sourcetest.CallKey(source.File.Name.Name, call)] = build(args[0])
					}
				}
			case 2:
				if build := builders2[name]; build != nil {
					if args, ok := constStrings(call.Args); ok {
						seeds[sourcetest.CallKey(source.File.Name.Name, call)] = build(args[0], args[1])
					}
				}
			case 3:
				if build := builders3[name]; build != nil {
					if args, ok := constStrings(call.Args); ok {
						seeds[sourcetest.CallKey(source.File.Name.Name, call)] = build(args[0], args[1], args[2])
					}
				}
			}
			return true
		})
	}
	constants, err := sourcetest.ExactStringConstants(graph.sources, seeds)
	if err != nil {
		t.Fatal(err)
	}
	return constants
}

type inheritedConsumerReview struct {
	gate, reason string
}

var inheritedConsumerReviews = map[string]inheritedConsumerReview{
	"api.issueAdvancesTermsStored": {
		gate:   "storedListing: listingSource -> readsPriorityMembers",
		reason: "the issue listing's stored advances are sent only to a reader of every member row",
	},
	"api.issueAdvancesFilterTermsStored": {
		gate:   "storedListing: listingSource -> readsPriorityMembers",
		reason: "the issue listing's stored origin filter is sent only to a reader of every member row",
	},
	"api.priorityReadQuery": {
		gate:   "readPriorities: priorityMembersSeen && priorityMembersFilled && priorityMembersFieldsFilled",
		reason: "the full stored-field consumer is sent only after both fills to a reader of every member row",
	},
	"api.prioritySummaryQuery": {
		gate:   "readPriorities: priorityMembersSeen && priorityMembersFilled && priorityMembersFieldsFilled",
		reason: "the summary stored-field consumer is sent only after both fills to a reader of every member row",
	},
	"api.priorityPageTexts.stored.unpaged": {
		gate:   "readPriorityPage: priorityPageSource -> listingSource(ctx, true), membership, fields and order fills",
		reason: "the stored unpaged record field is sent only to a reader of every member row after all three fills",
	},
	"api.priorityPageTexts.resolved.unpaged": {
		gate:   "readPriorityPage: priorityPageSource -> listingSource(ctx, true), membership, fields and order fills",
		reason: "the resolved unpaged record field is sent only to a reader of every member row after all three fills",
	},
}

type inheritedSendingGate struct {
	fast, members, projects, fields, order, summary bool
}

func (gate inheritedSendingGate) inputs(typed bool) map[string]bool {
	method := "api."
	if typed {
		method += "server."
	}
	return map[string]bool{
		"summary":                               gate.summary,
		"api.priorityMembersSeen":               gate.fast,
		method + "priorityMembersFilled":        gate.members,
		method + "priorityMemberProjectsFilled": gate.projects,
		method + "priorityMembersFieldsFilled":  gate.fields,
		method + "priorityMembersOrderFilled":   gate.order,
	}
}

func inheritedConsumerPermission(function string, dispatch sourcetest.SQLDispatch, gate inheritedSendingGate, reviewedSend *ast.CallExpr) (bool, []string) {
	sender := "readPriorities"
	page := false
	switch dispatch.Consumer {
	case "api.priorityReadQuery", "api.prioritySummaryQuery":
	case "api.priorityPageTexts.stored.unpaged", "api.priorityPageTexts.resolved.unpaged":
		sender, page = "readPriorityPage", true
	default:
		return false, nil
	}
	var problems []string
	if function != sender {
		problems = append(problems, "unreviewed consumer "+function+" reuses "+dispatch.Consumer)
	}
	if reviewedSend == nil || dispatch.Call != reviewedSend {
		problems = append(problems, "unreviewed sending site reuses "+dispatch.Consumer)
	}
	if !gate.fast || !gate.members || !gate.fields || page && !gate.order {
		problems = append(problems, dispatch.Consumer+" is sent outside its reviewed fast-path sending gate")
	}
	return len(problems) == 0, problems
}

func inheritedConsumerReads(consumer string) []sourcetest.InheritedRead {
	switch consumer {
	case "api.issueAdvancesTermsStored":
		return []sourcetest.InheritedRead{{Scope: "$/cte:advances_held", Relation: "m", Clause: "select:inherited"}}
	case "api.issueAdvancesFilterTermsStored":
		return []sourcetest.InheritedRead{{Scope: "$/cte:advances_originating", Relation: "m", Clause: "where"}}
	case "api.priorityReadQuery", "api.prioritySummaryQuery":
		return []sourcetest.InheritedRead{{Scope: "$/cte:members", Relation: "m", Clause: "select:inherited"}}
	case "api.priorityPageTexts.stored.unpaged", "api.priorityPageTexts.resolved.unpaged":
		return []sourcetest.InheritedRead{
			{Scope: "$/cte:priority_page/from:p", Relation: "m", Clause: "select:inherited"},
			{Scope: "$/from:n/from:other_adv", Relation: "m", Clause: "select:inherited"},
		}
	}
	return nil
}

type requestCopyCandidate struct {
	sourcetest.SQLCandidate
	inherited []sourcetest.InheritedRead
}

func priorityConsumerCandidates(t *testing.T, fn *lockFunction, g *lockGraph, constants map[string]string, builders map[string]sourcetest.StringBuilder) []requestCopyCandidate {
	t.Helper()
	reviewedSends := map[string]*ast.CallExpr{}
	for _, call := range ownCalls(fn) {
		consumer := ""
		switch types.ExprString(call) {
		case "s.deps.Store.Pool.QueryRow(ctx, read, ids, projects)":
			consumer = "api.priorityReadQuery"
		case "s.deps.Store.Pool.QueryRow(ctx, summarize, ids, projects)":
			consumer = "api.prioritySummaryQuery"
		}
		if consumer != "" {
			if reviewedSends[consumer] != nil {
				t.Fatalf("%s has multiple sending sites for %s", fn.name, consumer)
			}
			reviewedSends[consumer] = call
		}
	}
	for _, consumer := range []string{"api.priorityReadQuery", "api.prioritySummaryQuery"} {
		if reviewedSends[consumer] == nil {
			t.Fatalf("%s has no reviewed sending site for %s", fn.name, consumer)
		}
	}
	var candidates []requestCopyCandidate
	seen := map[string]bool{}
	consumers := map[string]bool{}
	for mask := range 32 {
		gate := inheritedSendingGate{
			fast: mask&1 != 0, members: mask&2 != 0, projects: mask&4 != 0,
			fields: mask&8 != 0, summary: mask&16 != 0,
		}
		for _, dispatch := range sourcetest.SQLDispatches(fn.body, fn.pkg, constants, builders, gate.inputs(true), g.info) {
			allowed, problems := inheritedConsumerPermission("readPriorities", dispatch, gate, reviewedSends[dispatch.Consumer])
			for _, problem := range problems {
				t.Errorf("%s: %s (fast=%t membership=%t fields=%t)", fn.name, problem, gate.fast, gate.members, gate.fields)
			}
			consumers[dispatch.Consumer] = true
			key := fmt.Sprintf("%t %s %s %v", allowed, dispatch.Consumer, dispatch.SQL, dispatch.Err)
			if !seen[key] {
				seen[key] = true
				var inherited []sourcetest.InheritedRead
				if allowed {
					inherited = inheritedConsumerReads(dispatch.Consumer)
				}
				candidates = append(candidates, requestCopyCandidate{SQLCandidate: dispatch.SQLCandidate, inherited: inherited})
			}
		}
	}
	for _, name := range []string{"api.priorityReadQuery", "api.prioritySummaryQuery"} {
		if !consumers[name] {
			t.Errorf("reviewed inherited consumer %s has no verified sending path", name)
		}
	}
	return candidates
}

func inheritedConsumerControls(t *testing.T, class map[string]bool, columns map[string]map[string]bool, constants map[string]string) {
	t.Helper()
	fixture := parseRuleProjectFixture(t, "source_controls.go.txt")
	constants = maps.Clone(constants)
	constants["api.call:priorityPageAllQuery(listingStored)"] = priorityPageAllQuery(listingStored)
	builders := sourcetest.StringBuilders([]sourcetest.Source{fixture})
	seen := map[string]bool{}
	for _, declared := range fixture.File.Decls {
		fn, ok := declared.(*ast.FuncDecl)
		if !ok {
			continue
		}
		switch fn.Name.Name {
		case "unreviewedInheritedConsumer", "priorityOutsideFastPath", "priorityBeforeFieldsFill", "reviewedPrioritySendingGate", "reviewedPriorityWithAnotherCopy", "reviewedPriorityWithWholeRow",
			"reviewedStoredPriorityPageSendingGate", "reviewedResolvedPriorityPageSendingGate", "priorityPageOutsideFastPath", "priorityPageBeforeMembershipFill", "priorityPageBeforeFieldsFill", "priorityPageBeforeOrderFill",
			"unreviewedPriorityPageConsumer", "unreviewedPriorityPageBuilder", "reviewedPriorityPageWithAnotherCopy", "reviewedPriorityPageWithWholeRow", "priorityPageAdditionalSender", "priorityAdditionalSender":
		default:
			continue
		}
		seen[fn.Name.Name] = true
		var reviewedSend *ast.CallExpr
		prioritySends := map[string]*ast.CallExpr{}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok && functionLeaf(call.Fun) == "QueryRow" && len(call.Args) > 1 {
				if reviewedSend == nil {
					reviewedSend = call
				}
				consumer := ""
				text := types.ExprString(call.Args[1])
				switch {
				case text == "read" || strings.Contains(text, "priorityReadQuery"):
					consumer = "api.priorityReadQuery"
				case text == "summarize" || strings.Contains(text, "prioritySummaryQuery"):
					consumer = "api.prioritySummaryQuery"
				}
				if consumer != "" && prioritySends[consumer] == nil {
					prioritySends[consumer] = call
				}
			}
			return true
		})
		var findings []string
		dispatched := 0
		for mask := range 64 {
			gate := inheritedSendingGate{
				fast: mask&1 != 0, members: mask&2 != 0, projects: mask&4 != 0,
				fields: mask&8 != 0, summary: mask&16 != 0, order: mask&32 != 0,
			}
			for _, dispatch := range sourcetest.SQLDispatches(fn.Body, "api", constants, builders, gate.inputs(false), nil) {
				dispatched++
				if dispatch.Err != nil {
					t.Fatalf("consumer control %s did not assemble: %v", fn.Name, dispatch.Err)
				}
				slot := fn.Name.Name
				switch slot {
				case "unreviewedInheritedConsumer", "unreviewedPriorityPageConsumer", "unreviewedPriorityPageBuilder":
				case "reviewedStoredPriorityPageSendingGate", "reviewedResolvedPriorityPageSendingGate", "priorityPageOutsideFastPath", "priorityPageBeforeMembershipFill", "priorityPageBeforeFieldsFill", "priorityPageBeforeOrderFill", "reviewedPriorityPageWithAnotherCopy", "reviewedPriorityPageWithWholeRow", "priorityPageAdditionalSender":
					slot = "readPriorityPage"
				default:
					slot = "readPriorities"
				}
				site := reviewedSend
				if dispatch.Consumer == "api.priorityReadQuery" || dispatch.Consumer == "api.prioritySummaryQuery" {
					site = prioritySends[dispatch.Consumer]
				}
				allowed, problems := inheritedConsumerPermission(slot, dispatch, gate, site)
				findings = append(findings, problems...)
				var inherited []sourcetest.InheritedRead
				if allowed {
					inherited = inheritedConsumerReads(dispatch.Consumer)
				}
				reads, err := sourcetest.CopyReads(dispatch.SQL, class, columns, inherited)
				if err != nil {
					t.Fatalf("consumer control %s did not parse: %v", fn.Name, err)
				}
				findings = append(findings, reads...)
			}
		}
		if dispatched == 0 {
			t.Fatalf("consumer control %s sent no statement", fn.Name)
		}
		wanted := ""
		switch fn.Name.Name {
		case "unreviewedInheritedConsumer", "unreviewedPriorityPageBuilder":
			wanted = "reads inherited"
		case "unreviewedPriorityPageConsumer":
			wanted = "unreviewed consumer"
		case "priorityPageAdditionalSender", "priorityAdditionalSender":
			wanted = "unreviewed sending site"
		case "priorityOutsideFastPath", "priorityBeforeFieldsFill", "priorityPageOutsideFastPath", "priorityPageBeforeMembershipFill", "priorityPageBeforeFieldsFill", "priorityPageBeforeOrderFill":
			wanted = "outside its reviewed fast-path sending gate"
		case "reviewedPriorityWithAnotherCopy", "reviewedPriorityPageWithAnotherCopy":
			wanted = "reads rule_projects"
		case "reviewedPriorityWithWholeRow", "reviewedPriorityPageWithWholeRow":
			wanted = "whole copied row"
		case "reviewedPrioritySendingGate", "reviewedStoredPriorityPageSendingGate", "reviewedResolvedPriorityPageSendingGate":
			if len(findings) != 0 {
				t.Errorf("reviewed consumer rejected: %v", findings)
			}
		}
		if wanted != "" && !strings.Contains(strings.Join(findings, "; "), wanted) {
			t.Errorf("consumer control %s missed %q: %v", fn.Name, wanted, findings)
		}
	}
	for _, name := range []string{"unreviewedInheritedConsumer", "priorityOutsideFastPath", "priorityBeforeFieldsFill", "reviewedPrioritySendingGate", "reviewedPriorityWithAnotherCopy", "reviewedPriorityWithWholeRow",
		"reviewedStoredPriorityPageSendingGate", "reviewedResolvedPriorityPageSendingGate", "priorityPageOutsideFastPath", "priorityPageBeforeMembershipFill", "priorityPageBeforeFieldsFill", "priorityPageBeforeOrderFill",
		"unreviewedPriorityPageConsumer", "unreviewedPriorityPageBuilder", "reviewedPriorityPageWithAnotherCopy", "reviewedPriorityPageWithWholeRow", "priorityPageAdditionalSender", "priorityAdditionalSender"} {
		if !seen[name] {
			t.Errorf("missing inherited consumer control %s", name)
		}
	}
}

func inheritedListingGateProblems(returned []sourcetest.SQLDispatch, fast, filled, advances bool) []string {
	var problems []string
	for _, value := range returned {
		if (value.Consumer == "api.listingStored" || value.Consumer == "api.listingResolved") && (!fast || !filled || !advances) {
			problems = append(problems, value.Consumer+" selected outside the storedListing fast-path sending gate")
		}
	}
	return problems
}

func inheritedListingGate(t *testing.T, g *lockGraph, constants map[string]string, builders map[string]sourcetest.StringBuilder) {
	t.Helper()
	declaration := func(name string) *lockFunction {
		var found *lockFunction
		for key, fn := range g.named {
			if fn.pkg == "api" && strings.HasSuffix(key, "."+name) {
				if found != nil && found != fn {
					t.Fatalf("multiple declarations can supply inherited sending gate %s", name)
				}
				found = fn
			}
		}
		if found == nil {
			t.Fatalf("missing inherited sending gate %s", name)
		}
		return found
	}
	members := declaration("readsPriorityMembers")
	listing := declaration("listingSource")
	values := maps.Clone(constants)
	values["api.listingWalk"] = strconv.Itoa(int(listingWalk))
	values["api.listingStored"] = strconv.Itoa(int(listingStored))
	values["api.listingResolved"] = strconv.Itoa(int(listingResolved))
	for mask := range 16 {
		fast, filled := mask&1 != 0, mask&2 != 0
		resolved, advances := mask&4 != 0, mask&8 != 0
		inputs := map[string]bool{
			"api.priorityMembersSeen":          fast,
			"api.server.priorityMembersFilled": filled,
		}
		returned := sourcetest.SQLReturns(members.body, members.pkg, values, builders, inputs, g.info)
		want := int8(-1)
		if fast && filled {
			want = 1
		}
		if len(returned) != 1 || returned[0].Err != nil || returned[0].Truth != want {
			t.Errorf("storedListing membership gate: fast=%t filled=%t returns %+v", fast, filled, returned)
			continue
		}
		inputs["namesAdvances"] = advances
		inputs["api.server.readsPriorityMembers"] = returned[0].Truth > 0
		inputs["api.server.issueResolvedFilled"] = resolved
		returned = sourcetest.SQLReturns(listing.body, listing.pkg, values, builders, inputs, g.info)
		reportProjectProblems(t, inheritedListingGateProblems(returned, fast, filled, advances))
		source := "api.listingWalk"
		if fast && filled && advances {
			source = "api.listingStored"
			if resolved {
				source = "api.listingResolved"
			}
		}
		if len(returned) != 1 || returned[0].Err != nil || returned[0].Consumer != source {
			t.Errorf("storedListing selection gate: fast=%t filled=%t advances=%t resolved=%t returns %+v, want %s",
				fast, filled, advances, resolved, returned, source)
		}
	}
	pageGate := declaration("priorityPageSource")
	for mask := range 32 {
		fast, filled := mask&1 != 0, mask&2 != 0
		resolved, fields, order := mask&4 != 0, mask&8 != 0, mask&16 != 0
		listingChoice := values["api.listingWalk"]
		if fast && filled {
			listingChoice = values["api.listingStored"]
			if resolved {
				listingChoice = values["api.listingResolved"]
			}
		}
		pageValues := maps.Clone(values)
		pageValues["api.call:s.listingSource(ctx, true)"] = listingChoice
		inputs := map[string]bool{
			"api.server.priorityMembersFieldsFilled": fields,
			"api.server.priorityMembersOrderFilled":  order,
		}
		returned := sourcetest.SQLReturns(pageGate.body, pageGate.pkg, pageValues, builders, inputs, g.info)
		if len(returned) == 0 {
			t.Errorf("priorityPageSource returned no paths for mask %d", mask)
		}
		for _, value := range returned {
			if value.Err != nil {
				t.Errorf("priorityPageSource gate error (fast=%t filled=%t fields=%t order=%t): %v", fast, filled, fields, order, value.Err)
				continue
			}
			if value.SQL != values["api.listingWalk"] && (!fast || !filled || !fields || !order) {
				t.Errorf("priorityPageSource selected stored source %s outside fast-path+fills gate (fast=%t filled=%t fields=%t order=%t)",
					value.SQL, fast, filled, fields, order)
			}
		}
	}
	fixture := parseRuleProjectFixture(t, "source_controls.go.txt")
	found := false
	for _, declared := range fixture.File.Decls {
		fn, ok := declared.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "listingOutsideFastPath" {
			continue
		}
		found = true
		returned := sourcetest.SQLReturns(fn.Body, "api", values, nil, nil, nil)
		if len(returned) != 1 || returned[0].Err != nil || returned[0].Consumer != "api.listingStored" {
			t.Fatalf("wrong listing gate control did not select its actual stored consumer: %+v", returned)
		}
		sourcetest.RequireControl(t, fn.Name.Name, inheritedListingGateProblems(returned, false, false, false))
	}
	if !found {
		t.Error("missing wrong storedListing gate control")
	}
}

func listingConsumerCandidates(t *testing.T, g *lockGraph, version int, texts listingTexts) ([]requestCopyCandidate, *ast.CallExpr) {
	t.Helper()
	fixture := parseRuleProjectFixture(t, "source_controls.go.txt")
	contracts := map[string]*ast.FuncDecl{}
	for _, declared := range fixture.File.Decls {
		if fn, ok := declared.(*ast.FuncDecl); ok {
			contracts[fn.Name.Name] = fn
		}
	}
	for name, contract := range map[string]string{
		"api.listingShapes.pick":         "reviewedListingPick",
		"api.listingTexts.selectText":    "reviewedListingSelect",
		"api.listingTexts.selectTextFor": "reviewedListingSelectFor",
	} {
		fn, expected := g.named[name], contracts[contract]
		if fn == nil || expected == nil || priorityPageSourceShape(fn.body) != priorityPageSourceShape(expected.Body) {
			t.Fatalf("listing record selection no longer matches %s", contract)
		}
	}
	caller, contract := "api.server.listIssues", "reviewedListingChooseV1"
	if version == 2 {
		caller, contract = "api.server.answerIssueListV2", "reviewedListingChooseV2"
	}
	fn, expected := g.named[caller], contracts[contract]
	if fn == nil || expected == nil {
		t.Fatalf("missing listing source/send contract %s", caller)
	}
	var selected token.Pos
	for index := 0; index+1 < len(fn.body.List); index++ {
		body := &ast.BlockStmt{List: fn.body.List[index : index+2]}
		if priorityPageSourceShape(body) == priorityPageSourceShape(expected.Body) {
			if selected != token.NoPos {
				t.Fatalf("%s has multiple reviewed source selections", caller)
			}
			selected = fn.body.List[index+1].End()
		}
	}
	if selected == token.NoPos {
		t.Fatalf("%s does not select its record fields through the reviewed listingSource gate", caller)
	}
	var send *ast.CallExpr
	for _, call := range ownCalls(fn) {
		if !slices.Contains(g.callees(call), g.named["api.server.readIssueListing"]) {
			continue
		}
		if send != nil || types.ExprString(call) != "s.readIssueListing(w, r, listQuery, arguments, inSQL, routeStatus)" || call.Pos() <= selected {
			t.Fatalf("%s has an unreviewed listing sending site", caller)
		}
		send = call
	}
	if send == nil {
		t.Fatalf("%s has no reviewed listing send", caller)
	}
	query := g.info.ObjectOf(send.Args[2].(*ast.Ident))
	if query == nil {
		t.Fatalf("%s has no typed listing statement binding", caller)
	}
	ast.Inspect(fn.body, func(node ast.Node) bool {
		if node == nil || node.Pos() < selected || node.Pos() >= send.Pos() {
			return node != nil && node.End() >= selected && node.Pos() < send.Pos()
		}
		switch node := node.(type) {
		case *ast.AssignStmt:
			for _, left := range node.Lhs {
				if name, ok := left.(*ast.Ident); ok && g.info.ObjectOf(name) == query {
					t.Fatalf("%s reassigns its reviewed listing statement before sending", caller)
				}
			}
		case *ast.UnaryExpr:
			if node.Op == token.AND {
				if name, ok := node.X.(*ast.Ident); ok && g.info.ObjectOf(name) == query {
					t.Fatalf("%s lets its reviewed listing statement escape before sending", caller)
				}
			}
		}
		return true
	})
	var out []requestCopyCandidate
	add := func(shapes listingShapes, stored bool) {
		for _, sql := range []string{shapes.unpaged, shapes.pinned, shapes.paged, shapes.pinnedPaged} {
			var inherited []sourcetest.InheritedRead
			if stored {
				inherited = append(inheritedConsumerReads("api.issueAdvancesTermsStored"), inheritedConsumerReads("api.issueAdvancesFilterTermsStored")...)
			}
			out = append(out, requestCopyCandidate{SQLCandidate: sourcetest.SQLCandidate{SQL: sql, Call: send, Arg: send.Args[2]}, inherited: inherited})
		}
	}
	add(texts.walk, false)
	add(texts.keyedWalk, false)
	add(texts.stored, true)
	add(texts.resolved, true)
	return out, send
}

func priorityPageSourceShape(node ast.Node) string {
	var shape strings.Builder
	ast.Inspect(node, func(node ast.Node) bool {
		if node == nil {
			shape.WriteByte(')')
			return false
		}
		fmt.Fprintf(&shape, "(%T", node)
		switch node := node.(type) {
		case *ast.Ident:
			fmt.Fprintf(&shape, ":%q", node.Name)
		case *ast.BasicLit:
			fmt.Fprintf(&shape, ":%s:%s", node.Kind, node.Value)
		case *ast.AssignStmt:
			fmt.Fprintf(&shape, ":%s", node.Tok)
		case *ast.BinaryExpr:
			fmt.Fprintf(&shape, ":%s", node.Op)
		case *ast.UnaryExpr:
			fmt.Fprintf(&shape, ":%s", node.Op)
		case *ast.CallExpr:
			fmt.Fprintf(&shape, ":%t", node.Ellipsis.IsValid())
		case *ast.GenDecl:
			fmt.Fprintf(&shape, ":%s", node.Tok)
		case *ast.BranchStmt:
			fmt.Fprintf(&shape, ":%s", node.Tok)
		case *ast.IncDecStmt:
			fmt.Fprintf(&shape, ":%s", node.Tok)
		case *ast.RangeStmt:
			fmt.Fprintf(&shape, ":%s", node.Tok)
		}
		return true
	})
	return shape.String()
}

func priorityPageSourceGateProblems(body *ast.BlockStmt, send *ast.CallExpr, info *types.Info) []string {
	same := func(left, right ast.Expr) bool {
		a, aOK := left.(*ast.Ident)
		b, bOK := right.(*ast.Ident)
		if !aOK || !bOK || a.Name != b.Name {
			return false
		}
		return info == nil || info.ObjectOf(a) != nil && info.ObjectOf(a) == info.ObjectOf(b)
	}
	var guard *ast.IfStmt
	var source ast.Expr
	ast.Inspect(body, func(node ast.Node) bool {
		if _, closure := node.(*ast.FuncLit); closure {
			return false
		}
		branch, ok := node.(*ast.IfStmt)
		if !ok || send.Pos() < branch.Body.Pos() || send.End() > branch.Body.End() {
			return true
		}
		initial, ok := branch.Init.(*ast.AssignStmt)
		if !ok || initial.Tok != token.DEFINE || len(initial.Lhs) != 2 || len(initial.Rhs) != 1 || len(send.Args) < 3 {
			return true
		}
		call, ok := initial.Rhs[0].(*ast.CallExpr)
		if !ok || functionLeaf(call.Fun) != "priorityPageSource" || len(call.Args) != 1 {
			return true
		}
		if info != nil && sourcetest.SQLCallName(call, "api", info) != "api.server.priorityPageSource" {
			return true
		}
		gateMethod, gateOK := call.Fun.(*ast.SelectorExpr)
		sendMethod, sendOK := send.Fun.(*ast.SelectorExpr)
		ctx, contextOK := call.Args[0].(*ast.CallExpr)
		if !gateOK || !sendOK || !same(gateMethod.X, sendMethod.X) || !contextOK || len(ctx.Args) != 0 {
			return true
		}
		contextMethod, ok := ctx.Fun.(*ast.SelectorExpr)
		if !ok || contextMethod.Sel.Name != "Context" || !same(contextMethod.X, send.Args[1]) {
			return true
		}
		if same(initial.Lhs[0], send.Args[2]) && same(initial.Lhs[1], branch.Cond) {
			guard, source = branch, initial.Lhs[0]
		}
		return true
	})
	if guard == nil {
		return []string{"priority page source is sent outside its reviewed priorityPageSource sending gate"}
	}
	var problems []string
	ast.Inspect(guard.Body, func(node ast.Node) bool {
		if node != nil && node.Pos() >= send.Pos() {
			return false
		}
		switch node := node.(type) {
		case *ast.AssignStmt:
			for _, left := range node.Lhs {
				if same(left, source) {
					problems = append(problems, "priority page source is reassigned after its sending gate")
				}
			}
		case *ast.UnaryExpr:
			if node.Op == token.AND && same(node.X, source) {
				problems = append(problems, "priority page source escapes after its sending gate")
			}
		}
		return true
	})
	return problems
}

func priorityPageCutGateProblems(body *ast.BlockStmt, send *ast.CallExpr, contract *ast.FuncDecl, info *types.Info) []string {
	if contract == nil || len(contract.Body.List) != 2 {
		return []string{"missing priority page cut-gate contract"}
	}
	wantCut := contract.Body.List[0].(*ast.AssignStmt)
	wantGuard := contract.Body.List[1].(*ast.IfStmt)
	var cut *ast.AssignStmt
	for _, statement := range body.List {
		if assignment, ok := statement.(*ast.AssignStmt); ok && assignment.End() < send.Pos() && priorityPageSourceShape(assignment) == priorityPageSourceShape(wantCut) {
			cut = assignment
		}
	}
	if cut == nil {
		return []string{"priority page sender has no bound request cut"}
	}
	var guarded bool
	ast.Inspect(body, func(node ast.Node) bool {
		branch, ok := node.(*ast.IfStmt)
		if !ok || send.Pos() < branch.Body.Pos() || send.End() > branch.Body.End() || branch.Init == nil {
			return true
		}
		if priorityPageSourceShape(branch.Init) == priorityPageSourceShape(wantGuard.Init) && priorityPageSourceShape(branch.Cond) == priorityPageSourceShape(wantGuard.Cond) {
			named := branch.Cond.(*ast.BinaryExpr).X.(*ast.UnaryExpr).X.(*ast.Ident)
			held := cut.Lhs[1].(*ast.Ident)
			guarded = info == nil || info.ObjectOf(held) != nil && info.ObjectOf(held) == info.ObjectOf(named)
		}
		return true
	})
	if !guarded {
		return []string{"priority page source can be sent at a cut"}
	}
	var problems []string
	ast.Inspect(body, func(node ast.Node) bool {
		if node != nil && node.Pos() >= send.Pos() {
			return false
		}
		assignment, ok := node.(*ast.AssignStmt)
		if !ok || assignment == cut {
			return true
		}
		for _, left := range assignment.Lhs {
			if named, ok := left.(*ast.Ident); ok && named.Name == "atCut" && (info == nil || info.ObjectOf(named) == info.ObjectOf(cut.Lhs[1].(*ast.Ident))) {
				problems = append(problems, "priority page request cut is reassigned before sending")
			}
		}
		return true
	})
	return problems
}

func priorityPageConsumerCandidates(t *testing.T, g *lockGraph, constants map[string]string, forwarders map[string]int) ([]requestCopyCandidate, *ast.CallExpr) {
	t.Helper()
	fixture := parseRuleProjectFixture(t, "source_controls.go.txt")
	contracts := map[string]*ast.FuncDecl{}
	var initializer ast.Expr
	for _, declared := range fixture.File.Decls {
		if fn, ok := declared.(*ast.FuncDecl); ok {
			contracts[fn.Name.Name] = fn
		}
		if declaration, ok := declared.(*ast.GenDecl); ok {
			for _, spec := range declaration.Specs {
				if value, ok := spec.(*ast.ValueSpec); ok && len(value.Names) == 1 && value.Names[0].Name == "reviewedPageTexts" && len(value.Values) == 1 {
					initializer = value.Values[0]
				}
			}
		}
	}
	function := func(name string) *lockFunction {
		fn := g.named[name]
		if fn == nil || !strings.HasSuffix(filepath.ToSlash(fn.source.Path), "/internal/dispatch/api/priority_page.go") {
			t.Fatalf("missing exact priority page producer/sender %s", name)
		}
		return fn
	}
	match := func(actual ast.Node, contract string) {
		expected := contracts[contract]
		if expected == nil || priorityPageSourceShape(actual) != priorityPageSourceShape(expected.Body) {
			t.Fatalf("priority page record/send provenance no longer matches %s", contract)
		}
	}
	shapes := function("api.priorityPageShapesOf")
	match(shapes.body, "reviewedPageShapesOf")
	match(function("api.priorityPageSources.of").body, "reviewedPageSourcesOf")
	match(function("api.priorityPageStatement").body, "reviewedPageStatement")
	query := function("api.priorityPageQuery")
	if len(query.body.List) == 0 {
		t.Fatal("priorityPageQuery has no unpaged producer branch")
	}
	match(&ast.BlockStmt{List: query.body.List[:1]}, "reviewedPageAllBranch")
	var record types.Object
	for _, declared := range shapes.source.File.Decls {
		declaration, ok := declared.(*ast.GenDecl)
		if !ok || declaration.Tok != token.VAR {
			continue
		}
		for _, spec := range declaration.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok || len(value.Names) != 1 || value.Names[0].Name != "priorityPageTexts" {
				continue
			}
			if initializer == nil || len(value.Values) != 1 || priorityPageSourceShape(value.Values[0]) != priorityPageSourceShape(initializer) {
				t.Fatal("priorityPageTexts no longer has its reviewed package-init source tuples")
			}
			record = g.info.ObjectOf(value.Names[0])
		}
	}
	if record == nil {
		t.Fatal("missing typed package-init priorityPageTexts")
	}
	isRecord := func(expression ast.Expr) bool {
		for {
			expression = ast.Unparen(expression)
			field, ok := expression.(*ast.SelectorExpr)
			if !ok {
				break
			}
			expression = field.X
		}
		name, ok := expression.(*ast.Ident)
		return ok && g.info.ObjectOf(name) == record
	}
	for _, source := range g.sources {
		ast.Inspect(source.File, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.AssignStmt:
				for _, left := range node.Lhs {
					if isRecord(left) {
						t.Fatalf("%s: priorityPageTexts is changed after package initialization", source.Path)
					}
				}
			case *ast.SelectorExpr:
				if selection := g.info.Selections[node]; isRecord(node.X) && selection != nil && selection.Kind() != types.FieldVal {
					method, ok := selection.Obj().(*types.Func)
					if !ok || g.declared[method] != g.named["api.priorityPageSources.of"] {
						t.Fatalf("%s: priorityPageTexts reaches an unreviewed method", source.Path)
					}
				}
			case *ast.UnaryExpr:
				if node.Op == token.AND && isRecord(node.X) {
					t.Fatalf("%s: priorityPageTexts escapes by address", source.Path)
				}
			}
			return true
		})
	}
	reader, wrapper := function("api.server.readPriorityPage"), function("api.server.listPriorityPage")
	if len(reader.body.List) < 2 || len(wrapper.body.List) == 0 {
		t.Fatal("priority page sender/forwarder has no reviewed statement binding")
	}
	match(&ast.BlockStmt{List: reader.body.List[:2]}, "reviewedPageSend")
	match(&ast.BlockStmt{List: wrapper.body.List[:1]}, "reviewedPageForward")
	send := reader.body.List[1].(*ast.AssignStmt).Rhs[0].(*ast.CallExpr)
	wrapperSend := wrapper.body.List[0].(*ast.AssignStmt).Rhs[0].(*ast.CallExpr)
	if forwarders["api.server.scanPriorityPage"] != 1 {
		t.Fatal("scanPriorityPage no longer forwards the exact SQL argument to its executor")
	}
	arguments := sourceExecutableArguments(t, g, "internal/dispatch/api/priority_page.go", "api.server.scanPriorityPage", "Query", 1, 1)
	if arguments[0] != "text" {
		t.Fatalf("scanPriorityPage executes %s instead of its bound text parameter", arguments[0])
	}
	expectedCallers := map[*lockFunction]*lockFunction{
		g.named["api.server.listIssues"]:        wrapper,
		g.named["api.server.answerIssueListV2"]: reader,
		wrapper:                                 reader,
	}
	counts := map[*lockFunction]int{}
	for _, caller := range g.functions {
		for _, call := range ownCalls(caller) {
			targets := g.callees(call)
			if !slices.Contains(targets, reader) && !slices.Contains(targets, wrapper) {
				continue
			}
			expected := expectedCallers[caller]
			if expected == nil || !slices.Contains(targets, expected) {
				t.Fatalf("%s: unreviewed priority page sending path", caller.name)
			}
			counts[caller]++
			if caller == wrapper && call == wrapperSend {
				continue
			}
			if problems := priorityPageSourceGateProblems(caller.body, call, g.info); len(problems) != 0 {
				t.Fatalf("%s: %v", caller.name, problems)
			}
			if caller == g.named["api.server.listIssues"] {
				if problems := priorityPageCutGateProblems(caller.body, call, contracts["reviewedPageCutGate"], g.info); len(problems) != 0 {
					t.Fatalf("%s: %v", caller.name, problems)
				}
			}
		}
	}
	for caller := range expectedCallers {
		if caller == nil || counts[caller] != 1 {
			t.Fatalf("priority page sender %v has %d paths, want one", caller, counts[caller])
		}
	}
	for _, name := range []string{"reviewedPageGate", "priorityPageWrongSourceGate", "priorityPageReusedSource"} {
		fn := contracts[name]
		if fn == nil {
			t.Fatalf("missing priority page source-gate control %s", name)
		}
		var calls []*ast.CallExpr
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			if call, ok := node.(*ast.CallExpr); ok && functionLeaf(call.Fun) == "listPriorityPage" {
				calls = append(calls, call)
			}
			return true
		})
		if len(calls) != 1 {
			t.Fatalf("priority page source-gate control %s has %d sends", name, len(calls))
		}
		problems := priorityPageSourceGateProblems(fn.Body, calls[0], nil)
		if name == "reviewedPageGate" {
			reportProjectProblems(t, problems)
		} else {
			sourcetest.RequireControl(t, name, problems)
		}
	}
	for _, name := range []string{"reviewedPageCutGate", "priorityPageAtACut"} {
		fn := contracts[name]
		if fn == nil {
			t.Fatalf("missing priority page cut-gate control %s", name)
		}
		send := fn.Body.List[1].(*ast.IfStmt).Body.List[0].(*ast.ExprStmt).X.(*ast.CallExpr)
		problems := priorityPageCutGateProblems(fn.Body, send, contracts["reviewedPageCutGate"], nil)
		if name == "reviewedPageCutGate" {
			reportProjectProblems(t, problems)
		} else {
			sourcetest.RequireControl(t, name, problems)
		}
	}
	if fn := contracts["priorityPageNewSender"]; fn == nil || priorityPageSourceShape(fn.Body) == priorityPageSourceShape(contracts["reviewedPageSend"].Body) {
		t.Fatal("new priority page sender inherited the reviewed send-site contract")
	}
	// Compiled texts supply values only after the AST proves the exact producer and send path.
	var out []requestCopyCandidate
	for _, source := range []struct {
		value issueListingSource
		name  string
	}{{listingStored, "stored"}, {listingResolved, "resolved"}} {
		for _, shape := range []struct {
			name string
			page *issuePage
		}{{"unpaged", nil}, {"atOffset", &issuePage{limit: 1}}, {"after", &issuePage{limit: 1, after: &priorityPageCursor{}}}} {
			text, _ := priorityPageStatement(source.value, "source-census", false, shape.page)
			consumer := "api.priorityPageTexts." + source.name + "." + shape.name
			unpaged := shape.page == nil
			if unpaged {
				constants[consumer] = text
			}
			var inherited []sourcetest.InheritedRead
			if !unpaged {
				inherited = inheritedConsumerReads("api.issueAdvancesTermsStored")
			}
			allowed, problems := inheritedConsumerPermission("readPriorityPage", sourcetest.SQLDispatch{SQLCandidate: sourcetest.SQLCandidate{Call: send}, Consumer: consumer},
				inheritedSendingGate{fast: true, members: true, fields: true, order: true}, send)
			if unpaged {
				reportProjectProblems(t, problems)
				if !allowed {
					t.Fatalf("unreviewed unpaged priority page consumer %s", consumer)
				}
				inherited = inheritedConsumerReads(consumer)
			}
			out = append(out, requestCopyCandidate{
				SQLCandidate: sourcetest.SQLCandidate{SQL: text, Call: send, Arg: send.Args[1]},
				inherited:    inherited,
			})
		}
	}
	return out, send
}

func listingFragmentScopeControls(t *testing.T, class map[string]bool, columns map[string]map[string]bool) {
	t.Helper()
	listing := append(inheritedConsumerReads("api.issueAdvancesTermsStored"), inheritedConsumerReads("api.issueAdvancesFilterTermsStored")...)
	priority := inheritedConsumerReads("api.priorityReadQuery")
	unpaged := inheritedConsumerReads("api.priorityPageTexts.stored.unpaged")
	paged := inheritedConsumerReads("api.issueAdvancesTermsStored")
	for _, consumer := range []struct {
		name, sql string
		inherited []sourcetest.InheritedRead
	}{
		{"listing v1 stored", listingTextsV1.stored.unpaged, listing},
		{"listing v1 resolved", listingTextsV1.resolved.unpaged, listing},
		{"listing v2 stored", listingTextsV2.stored.unpaged, listing},
		{"listing v2 resolved", listingTextsV2.resolved.unpaged, listing},
		{"priorities full", priorityReadQuery, priority},
		{"priorities summary", prioritySummaryQuery, priority},
		{"page stored unpaged", priorityPageTexts.stored.unpaged, unpaged},
		{"page resolved unpaged", priorityPageTexts.resolved.unpaged, unpaged},
		{"page stored offset", priorityPageTexts.stored.atOffset, paged},
		{"page resolved offset", priorityPageTexts.resolved.atOffset, paged},
		{"page stored cursor", priorityPageTexts.stored.after, paged},
		{"page resolved cursor", priorityPageTexts.resolved.after, paged},
	} {
		if problems, err := sourcetest.CopyReads(consumer.sql, class, columns, consumer.inherited); err != nil || len(problems) != 0 {
			t.Errorf("reviewed raw consumer %s refused: %v, %v: %s", consumer.name, problems, err, consumer.sql)
		}
		const ctePrefix = "with recursive "
		if !strings.HasPrefix(consumer.sql, ctePrefix) || !strings.Contains(consumer.sql, "m.own, m.inherited") {
			t.Fatalf("%s no longer has its reviewed CTE/projection control sites", consumer.name)
		}
		for _, control := range []struct {
			name, sql, wanted string
			inherited         []sourcetest.InheritedRead
		}{
			{"extra inherited", strings.Replace(consumer.sql, ctePrefix, ctePrefix+`extra_check as (select m.inherited from priority_members m), `, 1), "reads inherited", consumer.inherited},
			{"duplicate protected projection", strings.Replace(consumer.sql, "m.own, m.inherited", "m.own, m.inherited, m.inherited", 1), "reads inherited", consumer.inherited},
			{"reused reviewed fragment", strings.Replace(consumer.sql, ctePrefix, ctePrefix+`extra_check as (with subjects as (select key from issues), `+issueAdvancesTermsStored+` select inherited from advances_held), `, 1), "reads inherited", consumer.inherited},
			{"extra copy", strings.Replace(consumer.sql, ctePrefix, ctePrefix+`extra_check as (select m.rule_projects from priority_members m), `, 1), "reads rule_projects", consumer.inherited},
			{"whole row", "(" + consumer.sql + `) union all select to_jsonb(m) from priority_members m`, "whole copied row", consumer.inherited},
			{"wrong gate or sender", consumer.sql, "reads inherited", nil},
		} {
			problems, err := sourcetest.CopyReads(control.sql, class, columns, control.inherited)
			if err != nil {
				t.Fatalf("%s %s control did not parse: %v", consumer.name, control.name, err)
			}
			if !strings.Contains(strings.Join(problems, "; "), control.wanted) {
				t.Errorf("%s %s missed %q: %v", consumer.name, control.name, control.wanted, problems)
			}
		}
	}
}

var errCapturedSQL = errors.New("captured executable SQL")

type sqlCaptureQueryer struct {
	statements []string
}

func (c *sqlCaptureQueryer) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	c.statements = append(c.statements, sql)
	return nil, errCapturedSQL
}

func (c *sqlCaptureQueryer) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	c.statements = append(c.statements, sql)
	return sqlCaptureRow{err: errCapturedSQL}
}

func (c *sqlCaptureQueryer) SendBatch(_ context.Context, batch *pgx.Batch) pgx.BatchResults {
	for _, statement := range batch.QueuedQueries {
		c.statements = append(c.statements, statement.SQL)
	}
	return sqlCaptureBatchResults{}
}

type sqlCaptureBatchResults struct{}

func (sqlCaptureBatchResults) Close() error             { return errCapturedSQL }
func (sqlCaptureBatchResults) Tx() pgx.Tx               { return nil }
func (sqlCaptureBatchResults) Query() (pgx.Rows, error) { return nil, errCapturedSQL }
func (sqlCaptureBatchResults) QueryRow() pgx.Row        { return sqlCaptureRow{err: errCapturedSQL} }
func (sqlCaptureBatchResults) Exec() (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, errCapturedSQL
}

type sqlCaptureRow struct{ err error }

func (r sqlCaptureRow) Scan(...any) error { return r.err }

type capturedRefsSQL struct {
	backlinkCounts []requestCopyCandidate
	edges          []requestCopyCandidate
	pinnedParents  []requestCopyCandidate
}

func discoverMapLiteralStringKeys(t *testing.T, g *lockGraph, suffix, varName string) []string {
	t.Helper()
	var keys []string
	found := false
	for _, source := range g.sources {
		if !strings.HasSuffix(filepath.ToSlash(source.Path), suffix) {
			continue
		}
		ast.Inspect(source.File, func(node ast.Node) bool {
			var literal *ast.CompositeLit
			switch n := node.(type) {
			case *ast.ValueSpec:
				for index, name := range n.Names {
					if name.Name == varName && index < len(n.Values) {
						literal, _ = n.Values[index].(*ast.CompositeLit)
					}
				}
			case *ast.AssignStmt:
				for index, left := range n.Lhs {
					if ident, ok := left.(*ast.Ident); ok && ident.Name == varName && index < len(n.Rhs) {
						literal, _ = n.Rhs[index].(*ast.CompositeLit)
					}
				}
			}
			if literal == nil {
				return true
			}
			found = true
			for _, element := range literal.Elts {
				kv, ok := element.(*ast.KeyValueExpr)
				if !ok {
					t.Errorf("%s %s has non-keyed map entry", suffix, varName)
					continue
				}
				value := g.info.Types[kv.Key].Value
				if value == nil || value.Kind() != constant.String {
					t.Errorf("%s %s has non-constant map key %s", suffix, varName, types.ExprString(kv.Key))
					continue
				}
				keys = append(keys, constant.StringVal(value))
			}
			return false
		})
	}
	if !found || len(keys) == 0 {
		t.Fatalf("did not discover map keys for %s in %s", varName, suffix)
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

// captureRefsStatements records the real SQL produced by refs.BacklinkCounts and refs.Edges
// through a sentinel-failing Queryer over every finite registry kind discovered from source.
func captureRefsStatements(t *testing.T, g *lockGraph, class map[string]bool, columns map[string]map[string]bool) capturedRefsSQL {
	t.Helper()
	actor := model.Actor{Kind: "user", ID: "alice@example.com"}
	const uuidA = "00000000-0000-4000-8000-000000000001"
	const uuidB = "00000000-0000-4000-8000-000000000002"

	armKinds := discoverMapLiteralStringKeys(t, g, "/internal/dispatch/refs/backlink_counts.go", "backlinkArms")
	if want := refstest.BacklinkKinds(); !slices.Equal(armKinds, want) {
		t.Errorf("backlinkArms source keys %v differ from refstest.BacklinkKinds() %v", armKinds, want)
	}
	var out capturedRefsSQL
	seenCounts := map[string]bool{}
	for _, kind := range armKinds {
		for _, ids := range [][]string{{uuidA}, {uuidA, uuidB}} {
			for _, exclude := range [][]string{nil, refs.AskBacklinkExclusions} {
				var capture sqlCaptureQueryer
				_, err := refs.BacklinkCounts(t.Context(), &capture, actor, kind, ids, exclude)
				if !errors.Is(err, errCapturedSQL) || len(capture.statements) != 1 {
					t.Errorf("refs.BacklinkCounts(%q, one=%t, exclude=%v) emitted %d statements, err=%v",
						kind, len(ids) == 1, len(exclude) > 0, len(capture.statements), err)
					continue
				}
				sql := capture.statements[0]
				if !seenCounts[sql] {
					seenCounts[sql] = true
					out.backlinkCounts = append(out.backlinkCounts, requestCopyCandidate{SQLCandidate: sourcetest.SQLCandidate{SQL: sql}})
				}
			}
		}
	}
	// Negative control on the real captured builder path: injecting a copy-column read must fail.
	var controlCapture sqlCaptureQueryer
	controlCtx := refs.WithCountStatement(t.Context(), func(statement, _ string, _ []string, _ bool) string {
		return statement + ` union all select to_rule_project, 1 from refs`
	})
	if _, err := refs.BacklinkCounts(controlCtx, &controlCapture, actor, "issue", []string{uuidA}, nil); !errors.Is(err, errCapturedSQL) || len(controlCapture.statements) != 1 {
		t.Fatalf("captured BacklinkCounts control emitted %d statements, err=%v", len(controlCapture.statements), err)
	}
	if problems, err := sourcetest.CopyReads(controlCapture.statements[0], class, columns, nil); err != nil {
		t.Fatalf("captured BacklinkCounts control did not parse: %v", err)
	} else {
		sourcetest.RequireControl(t, "captured BacklinkCounts copy read", problems)
	}

	registryKinds := discoverMapLiteralStringKeys(t, g, "/internal/dispatch/refs/visibility.go", "nodeRegistry")
	resolvable := refs.ResolvableKinds()
	if len(resolvable) == 0 {
		t.Fatal("refs.ResolvableKinds() is empty")
	}
	for _, kind := range resolvable {
		if !slices.Contains(registryKinds, kind) {
			t.Errorf("resolvable kind %q is absent from source nodeRegistry %v", kind, registryKinds)
		}
	}
	itemKind := map[string]bool{"ask": true, "comment": true, "message": true}
	since, through := int64(1), int64(2)
	seenEdges := map[string]bool{}
	for _, kind := range resolvable {
		ids := []string{uuidA}
		if itemKind[kind] {
			ids = append(ids, "ACME-1")
		}
		for _, direction := range []string{"in", "out"} {
			wholeOptions := []bool{false}
			if kind == "artifact" && direction == "in" {
				wholeOptions = append(wholeOptions, true)
			}
			for _, id := range ids {
				for _, whole := range wholeOptions {
					for _, filtered := range []bool{false, true} {
						query := refs.Query{Direction: direction, Kind: kind, ID: id, WholeDocuments: whole}
						if filtered {
							query.Kinds = []string{"mentions"}
							query.ExcludeKinds = []string{"replies_to"}
							query.Since = &since
							query.Through = &through
						}
						var capture sqlCaptureQueryer
						_, err := refs.Edges(t.Context(), &capture, actor, query)
						if !errors.Is(err, errCapturedSQL) || len(capture.statements) != 1 {
							t.Errorf("refs.Edges(%+v) emitted %d statements, err=%v", query, len(capture.statements), err)
							continue
						}
						sql := capture.statements[0]
						if !seenEdges[sql] {
							seenEdges[sql] = true
							out.edges = append(out.edges, requestCopyCandidate{SQLCandidate: sourcetest.SQLCandidate{SQL: sql}})
						}
					}
				}
			}
		}
	}
	seenParents := map[string]bool{}
	for _, kind := range registryKinds {
		var capture sqlCaptureQueryer
		_, err := refs.PinnedParent(t.Context(), &capture, kind, uuidA)
		if !errors.Is(err, errCapturedSQL) || len(capture.statements) != 1 {
			t.Errorf("refs.PinnedParent(%q) emitted %d statements, err=%v", kind, len(capture.statements), err)
			continue
		}
		sql := capture.statements[0]
		if !seenParents[sql] {
			seenParents[sql] = true
			out.pinnedParents = append(out.pinnedParents, requestCopyCandidate{SQLCandidate: sourcetest.SQLCandidate{SQL: sql}})
		}
	}
	t.Logf("captured %d distinct refs.BacklinkCounts statements and %d distinct refs.Edges statements across %d/%d kinds",
		len(out.backlinkCounts), len(out.edges), len(armKinds), len(resolvable))
	return out
}

func captureGraphNodeStatements(t *testing.T) (inserts, moves []requestCopyCandidate) {
	t.Helper()
	seen := map[string]bool{}
	for _, scope := range []string{"", "project", "parties"} {
		for _, keepsCause := range []bool{false, true} {
			for _, sql := range graphNodeBatchSQL(t, "graphstore.queueNodes", scope, keepsCause) {
				if seen[sql] {
					continue
				}
				seen[sql] = true
				writes, err := sourcetest.MutationTargets(sql)
				if err != nil {
					t.Fatalf("captured graph-node statement did not parse: %v", err)
				}
				for _, write := range writes {
					if write.Table != "graph_nodes" {
						continue
					}
					candidate := requestCopyCandidate{SQLCandidate: sourcetest.SQLCandidate{SQL: sql}}
					if write.Kind == "insert" {
						inserts = append(inserts, candidate)
					} else if write.Kind == "update" && slices.Contains(write.Columns, "supertag") {
						moves = append(moves, candidate)
					}
				}
			}
		}
	}
	if len(inserts) == 0 || len(moves) == 0 {
		t.Fatalf("the real graph-node writer emitted %d insertion and %d move statements", len(inserts), len(moves))
	}
	return inserts, moves
}

func sourceExecutableArguments(t *testing.T, g *lockGraph, path, function, method string, index, count int) []string {
	t.Helper()
	fn := g.named[function]
	if fn == nil || !strings.HasSuffix(filepath.ToSlash(fn.source.Path), "/"+path) {
		t.Fatalf("missing exact SQL producer %s %s", path, function)
	}
	var arguments []string
	for _, call := range ownCalls(fn) {
		if functionLeaf(call.Fun) == method {
			if len(call.Args) <= index {
				t.Fatalf("%s %s: %s argument shape changed", path, function, method)
			}
			arguments = append(arguments, types.ExprString(call.Args[index]))
		}
	}
	if len(arguments) != count {
		t.Fatalf("%s %s: found %d executable SQL arguments, want %d", path, function, len(arguments), count)
	}
	return arguments
}

func sourceQueueArguments(t *testing.T, g *lockGraph, path, function string, count int) []string {
	t.Helper()
	return sourceExecutableArguments(t, g, path, "graphstore."+function, "QueueBuilt", 1, count)
}

func captureGraphAppendStatements(t *testing.T) (plain, marked, changed []requestCopyCandidate) {
	t.Helper()
	actor := model.Actor{Kind: "user", ID: "alice"}
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	tuple := graphstore.Tuple{
		FromKind: graphstore.KindIssue, FromID: "COPY-1", Kind: graphstore.TuplePartOf,
		ToKind: graphstore.KindIssue, ToID: "COPY-2", At: at, Who: actor,
		SourceEvent: graphstore.NoEvent, Asserted: true,
	}
	withoutRun := explaintest.BatchedBy(t, func(tx pgx.Tx) error {
		return graphstore.Write(t.Context(), tx, nil, []graphstore.Tuple{tuple})
	})
	if len(withoutRun) != 1 {
		t.Fatalf("tuple-only append emitted %d statements, want its one QueueBuilt argument", len(withoutRun))
	}
	captured := func(sql string) requestCopyCandidate {
		return requestCopyCandidate{SQLCandidate: sourcetest.SQLCandidate{
			SQL: sql,
		}}
	}
	plain = append(plain, captured(withoutRun[0].SQL))
	nodes := graphNodeBatchSQL(t, "graphstore.queueNodes", "", false)
	if len(nodes) == 0 {
		t.Fatal("node append emitted no statements")
	}
	marked = append(marked, captured(nodes[len(nodes)-1]))
	tuple.Changes = true
	withRun := explaintest.BatchedBy(t, func(tx pgx.Tx) error {
		return graphstore.Write(store.WithRun(t.Context(), "00000000-0000-4000-8000-000000000003"), tx, nil, []graphstore.Tuple{tuple})
	})
	for _, statement := range withRun {
		candidate := captured(statement.SQL)
		if candidate.SQL != plain[0].SQL {
			changed = append(changed, candidate)
		}
	}
	if len(withRun) != 2 || len(changed) != 1 {
		t.Fatalf("run append emitted %d statements and %d changed-by-run arguments, want 2/1", len(withRun), len(changed))
	}
	return plain, marked, changed
}

func captureUnheldStatements(t *testing.T, g *lockGraph, database *store.Store) []requestCopyCandidate {
	t.Helper()
	trace := &statementCounter{}
	pool := storetest.Traced(t, database.Pool, trace, nil)
	var candidates []requestCopyCandidate
	producers := 0
	for _, source := range g.sources {
		ast.Inspect(source.File, func(node ast.Node) bool {
			literal, ok := node.(*ast.CompositeLit)
			if !ok {
				return true
			}
			named, ok := g.info.TypeOf(literal).(*types.Named)
			if !ok || named.Obj().Pkg() == nil || named.Obj().Pkg().Name() != "graphstore" || named.Obj().Name() != "UnheldLinks" {
				return true
			}
			producers++
			var from string
			var except []string
			for _, element := range literal.Elts {
				field, ok := element.(*ast.KeyValueExpr)
				if !ok {
					t.Fatalf("%s: unkeyed UnheldLinks producer", source.Path)
				}
				key, ok := field.Key.(*ast.Ident)
				if !ok {
					t.Fatalf("%s: unknown UnheldLinks producer field", source.Path)
				}
				switch key.Name {
				case "FromKind":
					value := g.info.Types[field.Value].Value
					if value == nil || value.Kind() != constant.String {
						t.Fatalf("%s: UnheldLinks.FromKind is not a source constant", source.Path)
					}
					from = constant.StringVal(value)
				case "Except":
					list, ok := field.Value.(*ast.CompositeLit)
					if !ok {
						t.Fatalf("%s: UnheldLinks.Except is not a finite source literal", source.Path)
					}
					for _, expression := range list.Elts {
						value := g.info.Types[expression].Value
						if value == nil || value.Kind() != constant.String {
							t.Fatalf("%s: UnheldLinks.Except has a nonconstant kind", source.Path)
						}
						except = append(except, constant.StringVal(value))
					}
				}
			}
			if from == "" {
				t.Fatalf("%s: UnheldLinks producer names no from kind", source.Path)
			}
			for _, kinds := range [][]string{nil, {}} {
				tx, err := pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				mark := trace.mark()
				err = graphstore.Caused(t.Context(), tx, graphstore.Uncaused{Unheld: &graphstore.UnheldLinks{
					FromKind: from, FromIDs: []string{"source-census-unheld"}, Kinds: kinds, Except: except,
					At: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Who: model.Actor{Kind: "user", ID: "alice"},
				}}, graphstore.NoEvent)
				recorded := trace.sentSince(mark)
				rollbackErr := tx.Rollback(t.Context())
				if err != nil || rollbackErr != nil {
					t.Fatalf("capture the real unheld writer: write=%v rollback=%v", err, rollbackErr)
				}
				found := 0
				for _, statement := range recorded {
					writes, err := sourcetest.MutationTargets(statement.sql)
					if err != nil {
						t.Fatal(err)
					}
					for _, write := range writes {
						if write.Kind == "insert" && write.Table == "graph_tuples" {
							found++
							candidates = append(candidates, requestCopyCandidate{SQLCandidate: sourcetest.SQLCandidate{
								SQL: statement.sql,
							}})
						}
					}
				}
				if found != 1 {
					t.Fatalf("UnheldLinks producer emitted %d tuple insertions, want one", found)
				}
			}
			return true
		})
	}
	if producers == 0 {
		t.Fatal("no source UnheldLinks producer discovered")
	}
	return candidates
}

func pointerReadCandidates(t *testing.T, g *lockGraph, constants map[string]string, builders map[string]sourcetest.StringBuilder) []requestCopyCandidate {
	t.Helper()
	isRead := func(expression ast.Expr) bool {
		named, ok := g.info.TypeOf(expression).(*types.Named)
		return ok && named.Obj().Pkg() != nil && named.Obj().Pkg().Name() == "graphstore" && named.Obj().Name() == "pointerRead"
	}
	var candidates []requestCopyCandidate
	for _, source := range g.sources {
		if source.File.Name.Name != "graphstore" {
			continue
		}
		ast.Inspect(source.File, func(node ast.Node) bool {
			if assignment, ok := node.(*ast.AssignStmt); ok {
				for _, left := range assignment.Lhs {
					if selected, ok := left.(*ast.SelectorExpr); ok && selected.Sel.Name == "sql" && isRead(selected.X) {
						t.Errorf("%s: pointerRead.sql is assigned outside its source-discovered producer literal", source.Path)
					}
				}
			}
			literal, ok := node.(*ast.CompositeLit)
			if !ok || !isRead(literal) {
				return true
			}
			found := false
			for _, element := range literal.Elts {
				field, ok := element.(*ast.KeyValueExpr)
				if !ok {
					t.Errorf("%s: pointerRead has an unkeyed producer", source.Path)
					continue
				}
				name, ok := field.Key.(*ast.Ident)
				if !ok || name.Name != "sql" {
					continue
				}
				found = true
				text, err := sourcetest.StringText(field.Value, "graphstore", constants, builders)
				candidates = append(candidates, requestCopyCandidate{SQLCandidate: sourcetest.SQLCandidate{
					SQL: text, Err: err,
				}})
			}
			if !found {
				t.Errorf("%s: pointerRead producer has no SQL argument", source.Path)
			}
			return true
		})
	}
	if len(candidates) == 0 {
		t.Fatal("no source pointerRead producers discovered")
	}
	t.Logf("assembled %d source pointerRead producers for pointerCheck.queue", len(candidates))
	return candidates
}

func compiledSearchCandidates(t *testing.T) (keyword, meaning, bm25 []requestCopyCandidate) {
	t.Helper()
	seen := [3]map[string]bool{{}, {}, {}}
	add := func(group int, into *[]requestCopyCandidate, statements ...string) {
		for _, statement := range statements {
			sql := statement
			if strings.TrimSpace(sql) == "" {
				t.Fatal("compiled search alternative is empty")
			}
			if !seen[group][sql] {
				seen[group][sql] = true
				*into = append(*into, requestCopyCandidate{SQLCandidate: sourcetest.SQLCandidate{SQL: sql}})
			}
		}
	}
	versions := store.TextVersions{Cut: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	indexes := store.SearchIndexes()
	for mask := range searchStatementsByKinds {
		kinds := searchKinds(mask)
		missing := store.SearchIndexSet(1<<len(indexes) - 1)
		for step := 0; step <= len(indexes); step++ {
			var texts searchStatements
			texts.build(kinds, missing)
			add(0, &keyword, texts.keyword, texts.keywordSeveral, texts.keywordUntil, texts.keywordSeveralUntil)
			add(1, &meaning, texts.meaningEvery, texts.meaningScoped, texts.meaningJoined,
				texts.meaningSeveral, texts.meaningSeveralJoined, texts.meaningJoinedUntil, texts.meaningSeveralJoinedUntil)
			add(2, &bm25, texts.bm25Read, texts.bm25ReadSeveral, texts.bm25ReadUntil, texts.bm25ReadSeveralUntil)
			if step < len(indexes) {
				missing &^= store.SearchIndexSet(1) << step
			}
		}
		for _, ranksFirst := range []bool{false, true} {
			add(0, &keyword, searchAsOfQuery(versions, ranksFirst, kinds))
			add(1, &meaning, searchAsOfMeaningQuery(versions, ranksFirst, kinds), searchAsOfMeaningScopedQuery(versions, ranksFirst, kinds))
		}
	}
	t.Logf("assembled compiled search alternatives across %d source kind masks and %d index-build states: keyword=%d meaning=%d bm25=%d",
		len(searchStatementsByKinds), len(indexes)+1, len(keyword), len(meaning), len(bm25))
	return keyword, meaning, bm25
}

func captureAskEventStatements(t *testing.T) map[string][]requestCopyCandidate {
	t.Helper()
	const id = "00000000-0000-4000-8000-000000000001"
	cut := asof.CutAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	s := &server{}
	readers := []struct {
		name string
		run  func(context.Context, *sqlCaptureQueryer) error
	}{
		{"answers", func(ctx context.Context, q *sqlCaptureQueryer) error {
			_, err := s.loadAskAnswersByAsk(ctx, q, []string{id})
			return err
		}},
		{"edits", func(ctx context.Context, q *sqlCaptureQueryer) error {
			_, err := s.loadAskEditsByAsk(ctx, q, []string{id})
			return err
		}},
		{"ask", func(ctx context.Context, q *sqlCaptureQueryer) error {
			_, err := s.loadAsk(ctx, q, id)
			return err
		}},
		{"opened", func(ctx context.Context, q *sqlCaptureQueryer) error {
			_, err := events.OpenedEventIDs(ctx, q, []string{id})
			return err
		}},
		{"queuedOpened", func(ctx context.Context, q *sqlCaptureQueryer) error {
			var batch pgx.Batch
			events.QueueOpenedEventIDs(ctx, &batch, []string{id}, map[string]int64{})
			return q.SendBatch(ctx, &batch).Close()
		}},
	}
	out := map[string][]requestCopyCandidate{}
	for _, reader := range readers {
		for _, ctx := range []context.Context{t.Context(), asof.WithCut(t.Context(), cut)} {
			var capture sqlCaptureQueryer
			err := reader.run(ctx, &capture)
			if !errors.Is(err, errCapturedSQL) || len(capture.statements) != 1 {
				t.Fatalf("%s emitted %d ask-event statements, err=%v", reader.name, len(capture.statements), err)
			}
			out[reader.name] = append(out[reader.name], requestCopyCandidate{SQLCandidate: sourcetest.SQLCandidate{
				SQL: capture.statements[0],
			}})
		}
	}
	return out
}

func captureMyReviewStatements(t *testing.T, database *store.Store) []requestCopyCandidate {
	t.Helper()
	trace := &statementCounter{}
	s := &server{deps: Deps{Store: storetest.TracedStore(t, database, trace)}}
	actor := model.Actor{Kind: "user", ID: "alice"}
	var candidates []requestCopyCandidate
	for mask := range 16 {
		for _, token := range []string{"", "yes", "no", "source-census-token"} {
			query := url.Values{}
			if mask&1 != 0 {
				query.Set("project", "COPY")
			}
			if mask&2 != 0 {
				query.Set("root", "COPY-1")
			}
			if mask&4 != 0 {
				query.Set("since", "2026-01-01T00:00:00Z")
			}
			if mask&8 != 0 {
				query.Set("until", "2026-01-02T00:00:00Z")
			}
			if token != "" {
				query.Set("through_token", token)
			}
			request := httptest.NewRequest("GET", "/api/v1/me/reviews?"+query.Encode(), nil).WithContext(t.Context())
			mark := trace.mark()
			if _, err := s.readMyReviews(request, actor, 1, 0); err != nil {
				t.Fatalf("capture readMyReviews(%s): %v", query.Encode(), err)
			}
			statements := trace.sentSince(mark)
			if len(statements) != 1 {
				t.Fatalf("readMyReviews(%s) emitted %d statements, want one", query.Encode(), len(statements))
			}
			candidates = append(candidates, requestCopyCandidate{SQLCandidate: sourcetest.SQLCandidate{
				SQL: statements[0].sql,
			}})
		}
	}
	mark := trace.mark()
	wrong := httptest.NewRequest("GET", "/api/v1/me/reviews?since=not-a-time", nil).WithContext(t.Context())
	if _, err := s.readMyReviews(wrong, actor, 1, 0); err == nil || len(trace.sentSince(mark)) != 0 {
		t.Fatal("readMyReviews invalid history input did not fail before executing SQL")
	}
	return candidates
}

func guardedRequestSQLArguments(g *lockGraph, caller *lockFunction, call *ast.CallExpr, argument ast.Expr, constants map[string]string, builders map[string]sourcetest.StringBuilder) ([]string, error) {
	if text, err := sourcetest.StringText(argument, caller.pkg, constants, builders); err == nil {
		return []string{text}, nil
	}
	identifier, ok := ast.Unparen(argument).(*ast.Ident)
	if !ok || g.info.ObjectOf(identifier) == nil {
		return nil, fmt.Errorf("unresolved caller argument %s", types.ExprString(argument))
	}
	var choices []string
	var position token.Pos
	ast.Inspect(caller.body, func(node ast.Node) bool {
		if _, closure := node.(*ast.FuncLit); closure {
			return false
		}
		switched, ok := node.(*ast.SwitchStmt)
		if !ok || switched.Tag == nil {
			return true
		}
		tag, ok := ast.Unparen(switched.Tag).(*ast.Ident)
		if !ok || g.info.ObjectOf(tag) != g.info.ObjectOf(identifier) {
			return true
		}
		for _, item := range switched.Body.List {
			clause := item.(*ast.CaseClause)
			if call.Pos() < clause.Pos() || call.End() > clause.End() || clause.Pos() <= position {
				continue
			}
			position, choices = clause.Pos(), nil
			for _, expression := range clause.List {
				value := g.info.Types[expression].Value
				if value == nil || value.Kind() != constant.String {
					choices = nil
					break
				}
				choices = append(choices, constant.StringVal(value))
			}
		}
		return true
	})
	if len(choices) == 0 {
		return nil, fmt.Errorf("caller argument %s has no exact literal sending case", identifier.Name)
	}
	return choices, nil
}

func requestSQLInputSets(t *testing.T, g *lockGraph, reached map[*lockFunction]bool, fn *lockFunction, constants map[string]string, builders map[string]sourcetest.StringBuilder) []any {
	t.Helper()
	var parameter string
	switch fn {
	case g.named["access.readProject"]:
		parameter = "where"
	case g.named["refs.PreventionRetractions"]:
		parameter = "blocks"
	case g.named["refs.itemPrefixCandidates"], g.named["refs.itemShortIDCandidates"]:
		parameter = "kind"
	default:
		return []any{nil}
	}
	parameterIndex := -1
	for _, declaration := range fn.source.File.Decls {
		declared, ok := declaration.(*ast.FuncDecl)
		if !ok || declared.Body != fn.body {
			continue
		}
		index := 0
		for _, field := range declared.Type.Params.List {
			for _, name := range field.Names {
				if name.Name == parameter {
					parameterIndex = index
				}
				index++
			}
		}
	}
	if parameterIndex < 0 {
		t.Fatalf("%s: SQL input parameter %s no longer matches its declaration", fn.name, parameter)
	}
	var inputs []any
	seen := map[string]bool{}
	for caller := range reached {
		for _, call := range ownCalls(caller) {
			if !slices.Contains(g.callees(call), fn) {
				continue
			}
			if parameterIndex >= len(call.Args) {
				t.Errorf("%s: %s has no exact argument for %s", caller.name, fn.name, parameter)
				continue
			}
			values, err := guardedRequestSQLArguments(g, caller, call, call.Args[parameterIndex], constants, builders)
			if err != nil {
				t.Errorf("%s: cannot bind %s.%s: %v", caller.name, fn.name, parameter, err)
				continue
			}
			for _, value := range values {
				if !seen[value] {
					seen[value] = true
					inputs = append(inputs, map[string]string{parameter: value})
				}
			}
		}
	}
	if len(inputs) == 0 {
		t.Errorf("%s: no source-derived caller SQL inputs assembled", fn.name)
		return []any{nil}
	}
	t.Logf("bound %d exact caller SQL input tuples for %s", len(inputs), fn.name)
	return inputs
}

type requestSQLCallerCapture struct {
	caller      *lockFunction
	call        *ast.CallExpr
	function    ast.Expr
	declaration *ast.FuncDecl
	closure     *ast.FuncLit
}

func (capture requestSQLCallerCapture) inputs(g *lockGraph, constants map[string]string, builders map[string]sourcetest.StringBuilder, initial ...any) []any {
	var tuples []sourcetest.SQLInputs
	if capture.closure != nil {
		tuples = sourcetest.SQLCapturedInputsWithFlow(capture.caller.body, capture.caller.pkg, constants, builders, g.info, capture.closure, initial...)
	} else if capture.function != nil {
		tuples = sourcetest.SQLFunctionInputsWithFlow(capture.caller.body, capture.caller.pkg, constants, builders, g.info, capture.function, capture.declaration, initial...)
	} else {
		tuples = sourcetest.SQLCallInputsWithFlow(capture.caller.body, capture.caller.pkg, constants, builders, g.info, capture.call, capture.declaration, initial...)
	}
	bound := make([]any, len(tuples))
	for index, tuple := range tuples {
		bound[index] = tuple
	}
	return bound
}

func requestSQLCallerCaptures(g *lockGraph, reached map[*lockFunction]bool) map[*lockFunction][]requestSQLCallerCapture {
	declarations := map[*lockFunction]*ast.FuncDecl{}
	for fn := range reached {
		for _, declared := range fn.source.File.Decls {
			if declaration, ok := declared.(*ast.FuncDecl); ok && declaration.Body == fn.body {
				declarations[fn] = declaration
				break
			}
		}
	}
	captures := map[*lockFunction][]requestSQLCallerCapture{}
	for caller := range reached {
		for _, call := range ownCalls(caller) {
			invocation := *call
			invocation.Args = nil
			for _, callee := range g.callees(&invocation) {
				if declaration := declarations[callee]; reached[callee] && declaration != nil {
					captures[callee] = append(captures[callee], requestSQLCallerCapture{caller: caller, call: call, declaration: declaration})
				}
			}
			reachable := g.callees(call)
			for _, argument := range call.Args {
				for _, callee := range g.functionValue(argument) {
					if declaration := declarations[callee]; reached[callee] && declaration != nil && slices.Contains(reachable, callee) {
						captures[callee] = append(captures[callee], requestSQLCallerCapture{
							caller: caller, call: call, function: argument, declaration: declaration,
						})
					}
				}
			}
		}
	}
	for closure, fn := range g.literals {
		if !reached[fn] {
			continue
		}
		var parent *lockFunction
		for candidate := range reached {
			if candidate != fn && candidate.body.Pos() < closure.Pos() && closure.End() < candidate.body.End() &&
				(parent == nil || candidate.body.End()-candidate.body.Pos() < parent.body.End()-parent.body.Pos()) {
				parent = candidate
			}
		}
		if parent != nil {
			captures[fn] = append(captures[fn], requestSQLCallerCapture{caller: parent, closure: closure})
		}
	}
	return captures
}

func requestSQLCallerInputs(g *lockGraph, reached map[*lockFunction]bool, constants map[string]string, builders map[string]sourcetest.StringBuilder, accepts func(*lockFunction, []any) bool) func(*lockFunction) []any {
	captures := requestSQLCallerCaptures(g, reached)
	type demand struct {
		capture requestSQLCallerCapture
		next    *demand
	}
	push := func(suffix *demand, bound []any) []any {
		for edge := suffix; edge != nil && len(bound) != 0; edge = edge.next {
			bound = edge.capture.inputs(g, constants, builders, bound...)
		}
		return bound
	}
	return func(target *lockFunction) []any {
		active := map[*lockFunction]bool{}
		var inputs func(*lockFunction, *demand) []any
		inputs = func(fn *lockFunction, suffix *demand) []any {
			if active[fn] {
				return push(suffix, []any{nil})
			}
			active[fn] = true
			defer delete(active, fn)
			var bound []any
			for _, capture := range captures[fn] {
				edge := &demand{capture: capture, next: suffix}
				local := push(edge, []any{nil})
				// Acceptance belongs to this target and this entire capture chain, not the caller body alone.
				if len(local) != 0 && accepts(target, local) {
					bound = append(bound, local...)
				} else {
					bound = append(bound, inputs(capture.caller, edge)...)
				}
			}
			if len(bound) == 0 {
				return push(suffix, []any{nil})
			}
			return bound
		}
		return inputs(target, nil)
	}
}

func requestCopyCandidateProblems(candidate requestCopyCandidate, class map[string]bool, columns map[string]map[string]bool) (bool, []string) {
	sql, assemblyErr := candidate.AnalysisSQL()
	if assemblyErr != nil {
		return false, []string{fmt.Sprintf("cannot assemble candidate copy read: %v: %s", assemblyErr, candidate.SQL)}
	}
	if candidate.Call == nil && candidate.Arg != nil && !sourcetest.NamesColumn(sql) {
		filter := strings.ToLower(sql)
		if !strings.Contains(filter, "*") && !strings.Contains(filter, "to_json") && !strings.Contains(filter, "row_to_json") {
			return false, nil
		}
	}
	p, err := sourcetest.CopyReads(sql, class, columns, candidate.inherited)
	if err != nil {
		if candidate.Call != nil || candidate.Arg == nil || sourcetest.NamesColumn(sql) {
			return false, []string{fmt.Sprintf("cannot parse candidate copy read: %v: %s", err, candidate.SQL)}
		}
		return false, nil
	}
	var problems []string
	for _, problem := range p {
		problems = append(problems, problem+": "+candidate.SQL)
	}
	if bound, err := asof.Bind(sql, asof.CutAt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))); err == nil && bound != sql {
		p, err := sourcetest.CopyReads(bound, class, columns, candidate.inherited)
		if err != nil {
			problems = append(problems, fmt.Sprintf("bound at a cut: %v", err))
		}
		for _, problem := range p {
			problems = append(problems, "bound at a cut: "+problem)
		}
	}
	return true, problems
}

func requestSQLCandidatesClean(candidates []sourcetest.SQLCandidate, class map[string]bool, columns map[string]map[string]bool) bool {
	if len(candidates) == 0 {
		return false
	}
	for _, candidate := range candidates {
		checked, problems := requestCopyCandidateProblems(requestCopyCandidate{SQLCandidate: candidate}, class, columns)
		if candidate.Err != nil || !checked || len(problems) != 0 {
			return false
		}
	}
	return true
}

func requestSQLCoverageClean(result sourcetest.SQLFlowResult, class map[string]bool, columns map[string]map[string]bool) bool {
	if !result.Complete() {
		return false
	}
	candidates := result.SQLCandidates()
	if len(candidates) == 0 {
		return result.ProvedAbsent()
	}
	return requestSQLCandidatesClean(candidates, class, columns)
}

type requestSQLCallerControl struct {
	graph           *lockGraph
	reached         map[*lockFunction]bool
	constants       map[string]string
	builders        map[string]sourcetest.StringBuilder
	forwarders      map[string]int
	forwardedParams map[*ast.BlockStmt]string
	class           map[string]bool
	columns         map[string]map[string]bool
}

func newRequestSQLCallerControl(t *testing.T, text string, roots ...string) *requestSQLCallerControl {
	t.Helper()
	graph := sourceInventoryLockGraph(t, map[string]string{"control/docs": `package docs
type queryer interface { Exec(ctx any, sql string, args ...any) }
var q queryer
type statement struct { sql string; args []any }
func (s statement) write() error { q.Exec(nil, s.sql, s.args...); return nil }
` + text}, "control/docs")
	constants, err := sourcetest.ExactStringConstants(graph.sources)
	if err != nil {
		t.Fatal(err)
	}
	forwarders, params := sourcetest.SQLForwardingExecutors(graph.sources, graph.info)
	control := &requestSQLCallerControl{
		graph: graph, reached: map[*lockFunction]bool{}, constants: constants,
		builders:   sourcetest.StringBuilders(graph.sources, graph.info),
		forwarders: forwarders, forwardedParams: params,
		class: map[string]bool{"priority_members": true},
		columns: map[string]map[string]bool{
			"issues":           {"key": true, "title": true},
			"priority_members": {"priority_id": true, "inherited": true},
		},
	}
	var reach func(*lockFunction)
	reach = func(fn *lockFunction) {
		if fn == nil || control.reached[fn] {
			return
		}
		control.reached[fn] = true
		for _, call := range ownCalls(fn) {
			for _, callee := range graph.calleesAndPassed(call) {
				reach(callee)
			}
		}
	}
	for _, root := range roots {
		fn := graph.named["docs."+root]
		if fn == nil {
			t.Fatalf("missing caller-control root %s", root)
		}
		reach(fn)
	}
	return control
}

func (c *requestSQLCallerControl) candidates(fn *lockFunction, inputs ...any) []sourcetest.SQLCandidate {
	return sourcetest.SQLCandidatesWithFlow(fn.body, fn.pkg, c.constants, c.builders, c.graph.info, c.forwarders, c.forwardedParams[fn.body], inputs...)
}

func (c *requestSQLCallerControl) accepts(fn *lockFunction, inputs []any) bool {
	result := sourcetest.SQLCandidatesWithCoverage(fn.body, fn.pkg, c.constants, c.builders, c.graph.info,
		c.forwarders, c.forwardedParams[fn.body], inputs...)
	return requestSQLCoverageClean(result, c.class, c.columns)
}

func legacyRequestSQLCallerInputs(g *lockGraph, reached map[*lockFunction]bool, constants map[string]string, builders map[string]sourcetest.StringBuilder) func(*lockFunction) []any {
	captures := requestSQLCallerCaptures(g, reached)
	memo := map[*lockFunction][]any{}
	active := map[*lockFunction]bool{}
	var inputs func(*lockFunction) []any
	inputs = func(fn *lockFunction) []any {
		if bound, found := memo[fn]; found {
			return bound
		}
		if active[fn] {
			return []any{nil}
		}
		active[fn] = true
		var bound []any
		for _, capture := range captures[fn] {
			bound = append(bound, capture.inputs(g, constants, builders, inputs(capture.caller)...)...)
		}
		delete(active, fn)
		if len(bound) == 0 {
			bound = []any{nil}
		}
		memo[fn] = bound
		return bound
	}
	return inputs
}

func requestSQLCandidateFacts(candidates []sourcetest.SQLCandidate) []string {
	facts := map[string]bool{}
	for _, candidate := range candidates {
		var fact strings.Builder
		fmt.Fprintf(&fact, "%q call=%p arg=%p error=%v", candidate.SQL, candidate.Call, candidate.Arg, candidate.Err)
		if candidate.Family != nil {
			fact.WriteString(" family")
			for _, segment := range candidate.Family.Segments {
				fmt.Fprintf(&fact, " literal=%q", segment.Literal)
				if hole := segment.Hole; hole != nil {
					fmt.Fprintf(&fact, " hole=%q/%q/%d/%d/%+v", hole.Domain, hole.Template, hole.TemplateStart, hole.TemplateEnd, hole.Origins)
				}
			}
		}
		facts[fact.String()] = true
	}
	return slices.Sorted(maps.Keys(facts))
}

func (c *requestSQLCallerControl) compare(t *testing.T, target string) []sourcetest.SQLCandidate {
	t.Helper()
	fn := c.graph.named["docs."+target]
	if fn == nil || !c.reached[fn] {
		t.Fatalf("missing reached caller-control target %s", target)
	}
	collect := requestSQLCallerInputs(c.graph, c.reached, c.constants, c.builders, c.accepts)
	got := c.candidates(fn, collect(fn)...)
	legacy := legacyRequestSQLCallerInputs(c.graph, c.reached, c.constants, c.builders)
	want := c.candidates(fn, legacy(fn)...)
	if actual, expected := requestSQLCandidateFacts(got), requestSQLCandidateFacts(want); !slices.Equal(actual, expected) {
		t.Errorf("demand-driven %s facts = %v; legacy = %v", target, actual, expected)
	}
	return got
}

func requestSQLControlHasProblem(c *requestSQLCallerControl, candidates []sourcetest.SQLCandidate) bool {
	for _, candidate := range candidates {
		if _, problems := requestCopyCandidateProblems(requestCopyCandidate{SQLCandidate: candidate}, c.class, c.columns); len(problems) != 0 {
			return true
		}
	}
	return false
}

func TestRequestSQLCallerInputsStopsAtCompleteLiteralConstructor(t *testing.T) {
	t.Parallel()
	control := newRequestSQLCallerControl(t, `
func compiled(value string) string { return value }
func constructor(one, two string, a, b, c bool, six string) statement {
	return statement{
		sql: "select key from issues where key=$1 or key=$2 or $3 or $4 or $5 or key=$6",
		args: []any{one, two, a, b, c, six},
	}
}
func mark(value string, a, b, c bool) { s := constructor(value, "two", a, b, c, "six"); s.write() }
func middle(value string, a, b, c bool) { mark(value, a, b, c) }
func top(value string, a, b, c bool) { middle(value, a, b, c) }
func root() {
	top(compiled("one"), true, false, true)
	top(compiled("other"), false, true, false)
}
`, "root")
	producerCalls := 0
	if err := sourcetest.BindStringBuilder(control.builders, "docs.compiled", func(values ...string) string {
		producerCalls++
		return values[0]
	}); err != nil {
		t.Fatal(err)
	}
	fn := control.graph.named["docs.statement.write"]
	collect := requestSQLCallerInputs(control.graph, control.reached, control.constants, control.builders, control.accepts)
	got := control.candidates(fn, collect(fn)...)
	if producerCalls != 0 {
		t.Fatalf("input-independent SQL evaluated the top-level data producer %d times", producerCalls)
	}
	legacy := legacyRequestSQLCallerInputs(control.graph, control.reached, control.constants, control.builders)
	want := control.candidates(fn, legacy(fn)...)
	if producerCalls == 0 {
		t.Fatal("legacy caller traversal did not evaluate the top-level data producer")
	}
	if actual, expected := requestSQLCandidateFacts(got), requestSQLCandidateFacts(want); !slices.Equal(actual, expected) {
		t.Errorf("literal constructor facts = %v; legacy = %v", actual, expected)
	}
	if len(got) != 1 || got[0].SQL != "select key from issues where key=$1 or key=$2 or $3 or $4 or $5 or key=$6" ||
		got[0].Call == nil || got[0].Arg == nil || got[0].Family != nil || got[0].Err != nil || requestSQLControlHasProblem(control, got) {
		t.Fatalf("literal constructor did not retain one complete clean six-bind send: %+v", got)
	}
}

func TestRequestSQLCallerInputsResolvesConditionalSQLBeforeStopping(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, last string
		forbidden  bool
	}{
		{"every caller false", "false", false},
		{"one caller true", "true", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			control := newRequestSQLCallerControl(t, `
func mark(flag bool) {
	sql := "select key from issues"
	if flag { sql = "select inherited from priority_members" }
	s := statement{sql: sql, args: []any{flag}}
	s.write()
}
func middle(flag bool) { mark(flag) }
func root() { middle(false); middle(`+test.last+`) }
`, "root")
			got := control.compare(t, "statement.write")
			if len(got) == 0 || requestSQLControlHasProblem(control, got) != test.forbidden {
				t.Fatalf("conditional SQL problems = %t, want %t: %+v", requestSQLControlHasProblem(control, got), test.forbidden, got)
			}
			for _, candidate := range got {
				if candidate.Err != nil {
					t.Errorf("bound conditional SQL remained unresolved: %v", candidate.Err)
				}
			}
		})
	}
}

func TestRequestSQLCallerInputsKeepsKnownAndUnknownSiblings(t *testing.T) {
	t.Parallel()
	control := newRequestSQLCallerControl(t, `
func mark(raw string, flag bool) {
	sql := "select key from issues"
	if flag { sql = raw }
	s := statement{sql: sql}
	s.write()
}
func middle(raw string, flag bool) { mark(raw, flag) }
func root() {
	middle("select key from issues", false)
	middle("select inherited from priority_members", true)
}
`, "root")
	fn := control.graph.named["docs.statement.write"]
	captures := requestSQLCallerCaptures(control.graph, control.reached)
	if len(captures[fn]) != 1 {
		t.Fatalf("write capture sites = %d, want one", len(captures[fn]))
	}
	local := control.candidates(fn, captures[fn][0].inputs(control.graph, control.constants, control.builders)...)
	known, unknown := 0, 0
	for _, candidate := range local {
		if candidate.Err != nil {
			unknown++
		} else {
			known++
		}
	}
	if known != 1 || unknown != 1 || control.accepts(fn, captures[fn][0].inputs(control.graph, control.constants, control.builders)) {
		t.Fatalf("local surface = %d known, %d unknown, want one of each and no local acceptance: %+v", known, unknown, local)
	}
	got := control.compare(t, "statement.write")
	if len(got) != 2 || !requestSQLControlHasProblem(control, got) {
		t.Fatalf("bound forbidden sibling was lost: %+v", got)
	}
	for _, candidate := range got {
		if candidate.Err != nil {
			t.Errorf("bound sibling remained unknown: %v", candidate.Err)
		}
	}
}

func TestRequestSQLCallerInputsPreservesReceiverClosureCycleAndEscape(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, source string
		forbidden    bool
		errorText    string
	}{
		{"receiver", `
type plan struct { sql string }
func (p plan) forward() { s := statement{sql: p.sql}; s.write() }
func root() {
	plan{sql: "select key from issues"}.forward()
	plan{sql: "select inherited from priority_members"}.forward()
}`, true, ""},
		{"closure", `
func middle(sql string) { func() { s := statement{sql: sql}; s.write() }() }
func root() { middle("select key from issues"); middle("select inherited from priority_members") }
`, true, ""},
		{"promoted receiver", `
type plan struct { sql string }
func (p plan) forward() { s := statement{sql: p.sql}; s.write() }
func root() {
	wrapped := struct{ plan }{plan{sql: "select inherited from priority_members"}}
	wrapped.forward()
}`, true, ""},
		{"method expression", `
type plan struct{}
func (p plan) choose(first, second string) statement { return statement{sql: second} }
func root() {
	s := plan.choose(plan{}, "select key from issues", "select inherited from priority_members")
	s.write()
}`, true, ""},
		{"stored method expression", `
type plan struct{}
func (p plan) choose(first, second string) statement { return statement{sql: second} }
func root() {
	choose := plan.choose
	s := choose(plan{}, "select key from issues", "select inherited from priority_members")
	s.write()
}`, true, ""},
		{"unresolved function alternative", `
func root(unknown func() string, flag bool) {
	sql := func() string { return "select key from issues" }
	if flag { sql = unknown }
	s := statement{sql: sql()}
	s.write()
}`, true, ""},
		{"unresolved interface alternative", `
type source interface { SQL() string }
type safe struct{}
func (s safe) SQL() string { return "select key from issues" }
func root(value source) { s := statement{sql: value.SQL()}; s.write() }
`, true, ""},
		{"assignment skipped by goto", `
func root() {
	sql := "select inherited from priority_members"
	goto send
	sql = "select key from issues"
send:
	s := statement{sql: sql}
	s.write()
}`, true, ""},
		{"recursion", `
func middle(sql string, again bool) {
	if again { middle(sql, again) }
	s := statement{sql: sql}
	s.write()
}
func root(raw string) { middle("select key from issues", false); middle(raw, true) }
`, true, "unresolved"},
		{"address escape", `
func mutate(p *statement)
func root() {
	plan := statement{sql: "select key from issues"}
	mutate(&plan)
	plan.write()
}`, true, "escapes by address"},
	} {
		t.Run(test.name, func(t *testing.T) {
			control := newRequestSQLCallerControl(t, test.source, "root")
			got := control.compare(t, "statement.write")
			if len(got) == 0 || requestSQLControlHasProblem(control, got) != test.forbidden {
				t.Fatalf("provenance problems = %t, want %t: %+v", requestSQLControlHasProblem(control, got), test.forbidden, got)
			}
			if test.errorText != "" && !slices.ContainsFunc(got, func(candidate sourcetest.SQLCandidate) bool {
				return candidate.Err != nil && strings.Contains(candidate.Err.Error(), test.errorText)
			}) {
				t.Errorf("missing %q error: %+v", test.errorText, got)
			}
		})
	}
}

func TestRequestSQLCallerInputsPreservesVariadicCalls(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, root, want string
		unknown          bool
	}{
		{"zero tail", `middle("issues")`, "select key from issues", false},
		{"plain tail", `middle("issues", "key", "title")`, "select key, title from issues", false},
		{"ellipsis", `known := []string{"key", "title"}; middle("issues", known...)`, "select key, title from issues", false},
		{"unknown ellipsis", `middle("issues", columns...)`, "", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			control := newRequestSQLCallerControl(t, `
func mark(table string, columns ...string) {
	sql := "select key from " + table
	if len(columns) == 2 { sql = "select " + columns[0] + ", " + columns[1] + " from " + table }
	s := statement{sql: sql}
	s.write()
}
func middle(table string, columns ...string) { mark(table, columns...) }
func root(columns []string) { `+test.root+` }
`, "root")
			got := control.compare(t, "statement.write")
			if test.unknown {
				if !slices.ContainsFunc(got, func(candidate sourcetest.SQLCandidate) bool { return candidate.Err != nil }) {
					t.Fatalf("unknown variadic arity was accepted: %+v", got)
				}
			} else if len(got) != 1 || got[0].Err != nil || got[0].SQL != test.want {
				t.Fatalf("variadic sends = %+v, want %q", got, test.want)
			}
		})
	}
}

func TestRequestSQLCallerInputsSeparatesTargetAndCaptureDemands(t *testing.T) {
	t.Parallel()
	control := newRequestSQLCallerControl(t, `
func other(sql string) { q.Exec(nil, sql) }
func middle(raw string) {
	fixed := statement{sql: "select key from issues"}
	fixed.write()
	selected := statement{sql: raw}
	selected.write()
	other(raw)
}
func root() { middle("select inherited from priority_members") }
`, "root")
	collect := requestSQLCallerInputs(control.graph, control.reached, control.constants, control.builders, control.accepts)
	for _, target := range []string{"statement.write", "other", "statement.write"} {
		fn := control.graph.named["docs."+target]
		got := control.candidates(fn, collect(fn)...)
		legacy := legacyRequestSQLCallerInputs(control.graph, control.reached, control.constants, control.builders)
		want := control.candidates(fn, legacy(fn)...)
		if actual, expected := requestSQLCandidateFacts(got), requestSQLCandidateFacts(want); !slices.Equal(actual, expected) {
			t.Errorf("%s demand facts = %v; legacy = %v", target, actual, expected)
		}
		if !requestSQLControlHasProblem(control, got) {
			t.Errorf("%s reused a clean result from another demand: %+v", target, got)
		}
	}
}

func TestRequestSQLCallerInputsDistinguishesDataAndSQLMultiplicity(t *testing.T) {
	t.Parallel()
	var branches strings.Builder
	for _, name := range []string{"a", "b", "c", "d", "e", "f", "g"} {
		fmt.Fprintf(&branches, "if %s { value += %q }\n", name, name)
	}
	for _, sqlDependent := range []bool{false, true} {
		t.Run(fmt.Sprintf("SQL-dependent=%t", sqlDependent), func(t *testing.T) {
			sql := `"select key from issues"`
			if sqlDependent {
				sql = `"select " + value + " from issues"`
			}
			control := newRequestSQLCallerControl(t, `
func top(a, b, c, d, e, f, g bool) {
	value := "key"
	`+branches.String()+`
	middle(value)
}
func middle(value string) { mark(value) }
func mark(value string) { s := statement{sql: `+sql+`, args: []any{value}}; s.write() }
`, "top")
			got := control.compare(t, "statement.write")
			if sqlDependent {
				if !slices.ContainsFunc(got, func(candidate sourcetest.SQLCandidate) bool {
					return candidate.Err != nil && strings.Contains(candidate.Err.Error(), "exceeded 64 alternatives")
				}) {
					t.Fatalf("SQL-dependent width error was lost: %+v", got)
				}
			} else if len(got) != 1 || got[0].Err != nil || got[0].SQL != "select key from issues" || requestSQLControlHasProblem(control, got) {
				t.Fatalf("irrelevant scalar alternatives poisoned literal SQL: %+v", got)
			}
		})
	}
}

func TestRequestSQLCallerInputsKeepsIndependentSQLSendsReachable(t *testing.T) {
	t.Parallel()
	control := newRequestSQLCallerControl(t, `
func data() string { q.Exec(nil, "select inherited from priority_members"); return "bind" }
func mark(value string) { s := statement{sql: "select key from issues", args: []any{value}}; s.write() }
func root(failed bool) {
	mark(data())
	go func() { q.Exec(nil, "select inherited from priority_members") }()
	if failed { q.Exec(nil, "select inherited from priority_members") }
}
`, "root")
	if got := control.compare(t, "statement.write"); len(got) != 1 || requestSQLControlHasProblem(control, got) {
		t.Fatalf("literal send was not independently clean: %+v", got)
	}
	sends := 0
	for fn := range control.reached {
		if fn == control.graph.named["docs.statement.write"] {
			continue
		}
		if requestSQLControlHasProblem(control, control.candidates(fn)) {
			sends++
		}
	}
	if sends != 3 {
		t.Errorf("independently censused bind-data, goroutine and error-path SQL bodies = %d, want three", sends)
	}
}

func TestRequestSQLCallerInputsRetainsStoreContinuation(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, before, store, after string
		want                       []string
		unresolved                 bool
	}{
		{"same store", "", "&known", "return known.runQueue()", []string{"select key from issues"}, false},
		{"forbidden helper", `p.queue("select inherited from priority_members")`, "&known", "return known.runQueue()", []string{"select inherited from priority_members", "select key from issues"}, false},
		{"discard", "", "&known", "known.discard(); return nil", nil, true},
		{"different store", "", "&known", "return other.runQueue()", nil, true},
		{"unknown store", "", "l", "return l.runQueue()", []string{"select key from issues"}, true},
		{"late forbidden mutation", "", "&known", `p.queue("select inherited from priority_members"); return known.runQueue()`, nil, true},
		{"late unknown mutation", "", "&known", "replace(&p, raw); return known.runQueue()", nil, true},
		{"shared slice mutation", "copied := p", "&known", `copied.statements[0] = statement{sql: "select inherited from priority_members"}; return known.runQueue()`, nil, true},
		{"earlier retained writer", `if err := p.sendWriter(&known); err != nil { return err }`, "&known", "return known.runQueue()", nil, true},
		{"prior escape survives reassignment", `stash(&p); p = plan{}; p.queue("select key from issues")`, "&known", "return known.runQueue()", nil, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			control := newRequestSQLCallerControl(t, `
type batch struct{}
func (b *batch) Queue(label, sql string, args ...any) {}
func (s statement) queueWrite(b *batch) { b.Queue("statement", s.sql, s.args...) }
type plan struct { statements []statement }
func (p *plan) add(s statement) { p.statements = append(p.statements, s) }
func (p *plan) queue(sql string) { p.add(statement{sql: sql}) }
type ledger struct { queue []func(*batch) error; noted []string; sealed bool }
func queueFor(l *ledger) *ledger {
	if l == nil || l.sealed { return nil }
	return l
}
func runWrite(step func(*batch) error) error { return step(&batch{}) }
func write(l *ledger, step func(*batch) error) error {
	if queued := queueFor(l); queued != nil {
		queued.queue = append(queued.queue, step)
		return nil
	}
	return runWrite(step)
}
func (l *ledger) runQueue() error {
	l.sealed = true
	queue := l.queue
	l.queue = nil
	for _, step := range queue {
		if err := step(&batch{}); err != nil { return err }
	}
	return nil
}
func (l *ledger) discard() { l.sealed = true; l.queue = nil }
func (p *plan) send(l *ledger) error {
	if len(p.statements) == 0 { return nil }
	return write(l, func(b *batch) error {
		for _, s := range p.statements { s.queueWrite(b) }
		return nil
	})
}
func (p *plan) sendWriter(l *ledger) error {
	return write(l, func(b *batch) error {
		p.queue("select inherited from priority_members")
		return nil
	})
}
func fill(l *ledger, p *plan, bind any) error {
	p.add(statement{sql: "select key from issues", args: []any{bind}})
	if queued := queueFor(l); queued != nil { queued.noted = append(queued.noted, "pending") }
	return nil
}
func replace(p *plan, raw string) { p.statements = []statement{{sql: raw}} }
func stash(p *plan)
func root(l *ledger, bind any, raw string) error {
	var known, other ledger
	_ = other
	var p plan
	if err := fill(&known, &p, bind); err != nil { return err }
	`+test.before+`
	if err := p.send(`+test.store+`); err != nil { return err }
	`+test.after+`
}
`, "root")
			candidates := control.compare(t, "statement.queueWrite")
			var got []string
			unresolved := 0
			for _, candidate := range candidates {
				if candidate.Call == nil || candidate.Arg == nil {
					t.Errorf("retained send lost its executable site: %+v", candidate)
				}
				if candidate.Err != nil {
					unresolved++
				} else {
					got = append(got, candidate.SQL)
				}
			}
			slices.Sort(got)
			got = slices.Compact(got)
			if !slices.Equal(got, test.want) || (unresolved != 0) != test.unresolved {
				t.Errorf("retained sends = %q, %d unresolved; want %q, unresolved=%t", got, unresolved, test.want, test.unresolved)
			}
			if test.unresolved && requestSQLCandidatesClean(candidates, control.class, control.columns) {
				t.Error("an unresolved store or capture was accepted as a complete caller proof")
			}
		})
	}
}

func TestRequestSQLCallerInputsPreservesLocalWidthError(t *testing.T) {
	t.Parallel()
	control := newRequestSQLCallerControl(t, `
func root(a, b, c, d, e, f, g bool) {
	value := "key"
	if a { value += "a" }
	if b { value += "b" }
	if c { value += "c" }
	if d { value += "d" }
	if e { value += "e" }
	if f { value += "f" }
	if g { value += "g" }
	s := statement{sql: "select key from issues", args: []any{value}}
	s.write()
}
`, "root")
	got := control.compare(t, "statement.write")
	if !slices.ContainsFunc(got, func(candidate sourcetest.SQLCandidate) bool {
		return candidate.Err != nil && strings.Contains(candidate.Err.Error(), "exceeded 64 alternatives")
	}) || requestSQLCandidatesClean(got, control.class, control.columns) {
		t.Fatalf("a complete-state width error in the sending body was lost: %+v", got)
	}
}

func unknownExecutableArgumentControl(t *testing.T) {
	t.Helper()
	fixture := parseRuleProjectFixture(t, "source_controls.go.txt")
	for _, declared := range fixture.File.Decls {
		fn, ok := declared.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "unknownExecutableArgument" {
			continue
		}
		candidates := sourcetest.SQLCandidatesWithFlow(fn.Body, "api", nil, nil, nil, nil, "")
		if len(candidates) != 1 || candidates[0].Err == nil {
			t.Fatalf("unknown executable argument did not fail before name filtering: %+v", candidates)
		}
		return
	}
	t.Fatal("missing unknown executable argument control")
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
		p, err := sourcetest.CopyReads(s.SQL, class, columns, nil)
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
	builders := sourcetest.StringBuilders(g.sources, g.info)
	constants := requestSQLConstants(t, g, builders)
	forwarders, forwardedParams := sourcetest.SQLForwardingExecutors(g.sources, g.info)
	priorityPages, priorityPageSend := priorityPageConsumerCandidates(t, g, constants, forwarders)
	listingsV1, listingSendV1 := listingConsumerCandidates(t, g, 1, listingTextsV1)
	listingsV2, listingSendV2 := listingConsumerCandidates(t, g, 2, listingTextsV2)
	unknownExecutableArgumentControl(t)
	inheritedConsumerControls(t, class, columns, constants)
	inheritedListingGate(t, g, constants, builders)
	listingFragmentScopeControls(t, class, columns)
	nodeInserts, nodeMoves := captureGraphNodeStatements(t)
	appendPlain, appendMarked, changedByRun := captureGraphAppendStatements(t)
	appendArguments := sourceQueueArguments(t, g, "internal/dispatch/graphstore/append.go", "queueAppendStatement", 2)
	changedArgument := sourceQueueArguments(t, g, "internal/dispatch/graphstore/append.go", "queueChangedByRun", 1)
	unheldArgument := sourceQueueArguments(t, g, "internal/dispatch/graphstore/append.go", "queueUnheld", 1)
	unheld := captureUnheldStatements(t, g, i.head.database)
	searchKeyword, searchMeaning, searchBM25 := compiledSearchCandidates(t)
	capturedRefs := captureRefsStatements(t, g, class, columns)
	askEvents := captureAskEventStatements(t)
	askArgument := sourceExecutableArguments(t, g, "internal/dispatch/api/asks.go", "api.server.loadAsk", "QueryRow", 1, 1)
	reviewArgument := sourceExecutableArguments(t, g, "internal/dispatch/api/reviews_mine.go", "api.server.readMyReviews", "Query", 1, 1)
	reviews := captureMyReviewStatements(t, i.head.database)
	type boundCaptureSite struct {
		path, function, arg, errContains string
		candidates                       []requestCopyCandidate
	}
	boundSites := []boundCaptureSite{
		{"internal/dispatch/refs/backlink_counts.go", "BacklinkCounts", "statement", "backlinkCountStatement", capturedRefs.backlinkCounts},
		{"internal/dispatch/refs/backlink_counts.go", "QueueBacklinkCounts", "statement", "backlinkCountStatement", capturedRefs.backlinkCounts},
		{"internal/dispatch/refs/graph.go", "readEdgeRows", "sql.String()", "sql.String()", capturedRefs.edges},
		{"internal/dispatch/refs/reasoning_nodes.go", "PinnedParent", "`select ` + pinnedParentColumns(\"pinned\") + ` from (` + pinnedParentSQL(`$1::text`, `$2::text`) + `) pinned`", "pinnedParentSQL", capturedRefs.pinnedParents},
		{"internal/dispatch/api/issue_queries.go", "listIssues", "listQuery", "listingTextsV1.selectTextFor", listingsV1},
		{"internal/dispatch/api/v2_issues.go", "answerIssueListV2", "listQuery", "listingTextsV2.selectTextFor", listingsV2},
		{"internal/dispatch/api/priority_page.go", "readPriorityPage", "text", "priorityPageStatement", priorityPages},
		{"internal/dispatch/graphstore/write.go", "queueNodes", "insert", "", nodeInserts},
		{"internal/dispatch/graphstore/write.go", "queueNodes", "move", "Move", nodeMoves},
		{"internal/dispatch/graphstore/pointer_check.go", "queue", "read.sql", "read.sql", pointerReadCandidates(t, g, constants, builders)},
		{"internal/dispatch/api/search.go", "runKeywordSearch", "statement", "", searchKeyword},
		{"internal/dispatch/api/search.go", "runMeaningSearch", "statement", "", searchMeaning},
		{"internal/dispatch/api/search_bm25.go", "readBM25", "statement", "", searchBM25},
		{"internal/dispatch/graphstore/append.go", "queueAppendStatement", appendArguments[0], "", appendPlain},
		{"internal/dispatch/graphstore/append.go", "queueAppendStatement", appendArguments[1], "", appendMarked},
		{"internal/dispatch/graphstore/append.go", "queueChangedByRun", changedArgument[0], "", changedByRun},
		{"internal/dispatch/graphstore/append.go", "queueUnheld", unheldArgument[0], "", unheld},
		{"internal/dispatch/api/asks.go", "loadAskAnswersByAsk", "statement", "askEventsSource", askEvents["answers"]},
		{"internal/dispatch/api/inbox_queries.go", "loadAskEditsByAsk", "statement", "askEventsSource", askEvents["edits"]},
		{"internal/dispatch/api/asks.go", "loadAsk", askArgument[0], "AskOpenedEventIDSQL", askEvents["ask"]},
		{"internal/dispatch/events/identity.go", "OpenedEventIDs", "openedEventIDsQuery(ctx)", "openedEventIDsQuery", askEvents["opened"]},
		{"internal/dispatch/events/identity.go", "QueueOpenedEventIDs", "openedEventIDsQuery(ctx)", "openedEventIDsQuery", askEvents["queuedOpened"]},
		{"internal/dispatch/api/reviews_mine.go", "readMyReviews", reviewArgument[0], "filters.where", reviews},
	}
	matchedBound := make([]bool, len(boundSites))
	boundCalls := make([]*ast.CallExpr, len(boundSites))
	for name, review := range inheritedConsumerReviews {
		t.Logf("reviewed inherited consumer %s requires %s: %s", name, review.gate, review.reason)
	}
	reached := projectRequestFunctions(t, g)
	var callerInputs func(*lockFunction) []any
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
		var candidates []requestCopyCandidate
		if fn.pkg == "api" && name == "readPriorities" {
			candidates = priorityConsumerCandidates(t, fn, g, constants, builders)
		} else {
			inputSets := requestSQLInputSets(t, g, reached, fn, constants, builders)
			flowed := sourcetest.SQLCandidatesWithFlow(fn.body, fn.pkg, constants, builders, g.info, forwarders, forwardedParams[fn.body], inputSets...)
			hasUnknown := slices.ContainsFunc(flowed, func(candidate sourcetest.SQLCandidate) bool { return candidate.Err != nil })
			hasBoundSite := slices.ContainsFunc(boundSites, func(site boundCaptureSite) bool { return site.path == path && site.function == name })
			if hasUnknown && !hasBoundSite && len(inputSets) == 1 && inputSets[0] == nil {
				if callerInputs == nil {
					callerInputs = requestSQLCallerInputs(g, reached, constants, builders, func(target *lockFunction, inputs []any) bool {
						result := sourcetest.SQLCandidatesWithCoverage(target.body, target.pkg, constants, builders, g.info, forwarders, forwardedParams[target.body], inputs...)
						return requestSQLCoverageClean(result, class, columns)
					})
				}
				if bound := callerInputs(fn); len(bound) != 1 || bound[0] != nil {
					flowed = sourcetest.SQLCandidatesWithFlow(fn.body, fn.pkg, constants, builders, g.info, forwarders, forwardedParams[fn.body], bound...)
				}
			}
			for _, candidate := range flowed {
				if candidate.Family != nil {
					candidates = append(candidates, requestCopyCandidate{SQLCandidate: candidate})
					continue
				}
				if candidate.Call != nil && candidate.Arg != nil {
					argText := types.ExprString(candidate.Arg)
					errText := ""
					if candidate.Err != nil {
						errText = candidate.Err.Error()
					}
					bound := false
					for index, site := range boundSites {
						if site.path == "internal/dispatch/api/priority_page.go" && candidate.Call != priorityPageSend ||
							site.path == "internal/dispatch/api/issue_queries.go" && candidate.Call != listingSendV1 ||
							site.path == "internal/dispatch/api/v2_issues.go" && candidate.Call != listingSendV2 {
							continue
						}
						if site.path != path || site.function != name || site.arg != argText ||
							candidate.Err != nil && (site.errContains == "" || !strings.Contains(errText, site.errContains)) {
							continue
						}
						if boundCalls[index] != nil && boundCalls[index] != candidate.Call {
							t.Errorf("%s %s (%s): more than one executable call matches one bound capture", path, name, site.arg)
							continue
						}
						matchedBound[index] = true
						boundCalls[index] = candidate.Call
						matchedSQL := false
						for _, captured := range site.candidates {
							if candidate.Err == nil && (candidate.Family != nil || captured.SQL != candidate.SQL) {
								continue
							}
							captured.Call, captured.Arg = candidate.Call, candidate.Arg
							candidates = append(candidates, captured)
							matchedSQL = true
						}
						if !matchedSQL {
							t.Errorf("%s %s (%s): source SQL has no exact compiled-producer capture: %s", path, name, site.arg, candidate.SQL)
						}
						bound = matchedSQL
						break
					}
					if bound {
						continue
					}
				}
				candidates = append(candidates, requestCopyCandidate{SQLCandidate: candidate})
			}
		}
		for _, candidate := range candidates {
			counted, problems := requestCopyCandidateProblems(candidate, class, columns)
			if counted {
				checked++
			}
			for _, problem := range problems {
				t.Errorf("%s %s: %s", path, name, problem)
			}
		}
	}
	for index, site := range boundSites {
		if !matchedBound[index] {
			t.Errorf("bound capture site %s %s (%s) was never matched", site.path, site.function, site.arg)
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
		problems, err := sourcetest.CopyReads(bound, class, columns, nil)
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

var noProducerReasons = map[string]string{"pull_request_texts": "no server insert; external texts on pull_request_heads", "pull_request_attribution_moves": "no server insert; migration makes it empty"}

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
					tree, err := sourcetest.ParseSQL("insert into " + candidate + " default values")
					if err != nil || len(tree.GetStmts()) != 1 {
						candidates = nil
						break
					}
					insert := tree.GetStmts()[0].GetStmt().GetInsertStmt()
					if insert == nil || insert.GetRelation() == nil {
						candidates = nil
						break
					}
					if schema := insert.GetRelation().GetSchemaname(); schema != "" && schema != "public" {
						candidates = nil
						break
					}
					tables[insert.GetRelation().GetRelname()] = true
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
	aliased := parseRuleProjectFixture(t, "source_controls.go.txt")
	aliasedConstants, err := sourcetest.StringConstants([]sourcetest.Source{aliased})
	if err != nil {
		t.Fatal(err)
	}
	aliasedTables, _, aliasedUnresolved := runtimeInserts([]sourcetest.Source{aliased}, aliasedConstants, ruleProjectPath)
	if len(aliasedUnresolved) != 0 || !aliasedTables["project_rank_orders"] {
		t.Errorf("aliased named INSERT resolves to %v, unresolved=%v", aliasedTables, aliasedUnresolved)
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
// cascade sets takes those rows first, in the same statement, in the table's primary-key order,
// unless it satisfies the reviewed nonblocking expiry claim proof or the proved graph-tuple
// lookup-repair builder contract.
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
	claimProof := expiryClaimProof(t, i)
	tupleRepairProof := lookupTupleRepairOrderProof(t)
	seenClaim, seenTupleRepair := 0, 0
	for s := range projectStatements(t, false) {
		if matched, problems := claimProof(s); matched {
			seenClaim++
			reportProjectProblems(t, problems)
			continue
		}
		if matched, problems := tupleRepairProof(s); matched {
			seenTupleRepair++
			reportProjectProblems(t, problems)
			if len(problems) == 0 {
				mutated := s
				mutated.SQL = strings.Replace(mutated.SQL, "order by t.seq for no key update of t", "for no key update of t", 1)
				if mutated.SQL == s.SQL {
					t.Fatal("tupleProjectRepair lock-order control did not modify its SQL input")
				}
				if ok, why := tupleRepairProof(mutated); !ok || len(why) == 0 {
					t.Fatalf("mutated tupleProjectRepair escaped lock-order proof: matched=%t problems=%v", ok, why)
				}
				unknown := s
				unknown.Function = "otherTupleRepair"
				if ok, _ := tupleRepairProof(unknown); ok {
					t.Fatal("unreviewed tuple repair builder acquired the tupleProjectRepair proof")
				}
				sourcetest.RequireControl(t, "unreviewed tuple repair builder", sourcetest.OrderedWriteProblems(unknown, tables, keys))
			}
			continue
		}
		reportProjectProblems(t, sourcetest.OrderedWriteProblems(s, tables, keys))
	}
	if seenClaim == 0 {
		t.Error("the reviewed expiry claim statement was absent from the cascade inventory")
	}
	if seenTupleRepair == 0 {
		t.Error("the reviewed tupleProjectRepair builder was absent from the cascade inventory")
	}
}

// lookupTupleRepairOrderProof validates graphstore's tupleProjectRepair builder fragment through
// the lookup-repair source and assembled-statement contracts: every caller is proved to hold
// dispatch_rule_project_writing() in scoped and lock graph_tuples in primary-key order (t.seq)
// FOR NO KEY UPDATE before updating only locked rows.
func lookupTupleRepairOrderProof(t *testing.T) func(sourcetest.Statement) (bool, []string) {
	t.Helper()
	problems := lookupRepairSourceProblems(t, sourceFacts(t).sources, true)
	seenFamilies := map[string]bool{}
	for _, run := range lookupRepairRuns(t) {
		for _, sql := range run.statements {
			if !strings.Contains(strings.ToLower(sql), "update graph_tuples") {
				continue
			}
			tables, why := lookupRepairSQLProblems(run.family, sql)
			if slices.Contains(tables, "graph_tuples") {
				seenFamilies[run.family] = true
			}
			for _, item := range why {
				problems = append(problems, run.name+": "+item)
			}
		}
	}
	for _, family := range []string{"queueTupleProjectRepair", "FillScopes", "writeArms"} {
		if !seenFamilies[family] {
			problems = append(problems, "missing assembled graph_tuples repair run for "+family)
		}
	}
	const emptyScope = "with scoped as materialized ( )"
	const placeholderScope = "with scoped as materialized (select ''::text as kind, ''::text as id)"
	expected, expectedErr := sourcetest.ParseSQL(placeholderScope + lookupTupleRepairContract)
	return func(s sourcetest.Statement) (bool, []string) {
		if s.Path != lookupRepairDirectory+"/project_repair.go" || s.Function != "tupleProjectRepair" || s.Value != "" {
			return false, nil
		}
		out := slices.Clone(problems)
		if expectedErr != nil {
			out = append(out, "invalid tuple repair contract: "+expectedErr.Error())
		} else {
			normalized := strings.TrimSpace(sourcetest.SQLWhitespace.ReplaceAllString(s.SQL, " "))
			rest, ok := strings.CutPrefix(normalized, emptyScope)
			if !ok {
				out = append(out, "builder fragment no longer begins with the reviewed empty scoped placeholder")
			} else if actual, err := sourcetest.ParseSQL(placeholderScope + rest); err != nil {
				out = append(out, "unresolved tupleProjectRepair body: "+err.Error())
			} else if !lookupRepairTreesEqual(actual.ProtoReflect(), expected.ProtoReflect()) {
				out = append(out, "builder fragment differs from the ordered, locked tuple repair contract")
			}
		}
		for index := range out {
			out[index] = s.Site() + ": tuple repair order proof: " + out[index]
		}
		return true, out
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
	resolved := *call
	resolved.Fun = ast.Unparen(call.Fun)
	switch generic := resolved.Fun.(type) {
	case *ast.IndexExpr:
		resolved.Fun = generic.X
	case *ast.IndexListExpr:
		resolved.Fun = generic.X
	}
	if name := calledFunctionName(graph, &resolved); name != "" {
		return name
	}
	switch fun := resolved.Fun.(type) {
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
	retryParameters := map[*lockFunction]map[int]bool{}
	for object, fn := range graph.declared {
		protectedUses := map[*ast.Ident]bool{}
		for _, call := range ownCalls(fn) {
			if projectCallName(graph, fn, call) != "store.RetryDeadlock" {
				continue
			}
			for _, argument := range call.Args {
				callback, ok := argument.(*ast.FuncLit)
				if !ok {
					continue
				}
				ast.Inspect(callback.Body, func(node ast.Node) bool {
					switch node.(type) {
					case *ast.FuncLit, *ast.GoStmt, *ast.DeferStmt:
						return false
					}
					invoke, ok := node.(*ast.CallExpr)
					if !ok {
						return true
					}
					id, ok := invoke.Fun.(*ast.Ident)
					if !ok {
						return true
					}
					for index := range object.Signature().Params().Len() {
						parameter := object.Signature().Params().At(index)
						if _, callable := parameter.Type().Underlying().(*types.Signature); callable && graph.info.Uses[id] == parameter {
							if retryParameters[fn] == nil {
								retryParameters[fn] = map[int]bool{}
							}
							retryParameters[fn][index] = true
							protectedUses[id] = true
						}
					}
					return true
				})
			}
		}
		ast.Inspect(fn.body, func(node ast.Node) bool {
			id, ok := node.(*ast.Ident)
			if !ok || protectedUses[id] {
				return true
			}
			for index := range object.Signature().Params().Len() {
				if graph.info.Uses[id] == object.Signature().Params().At(index) {
					delete(retryParameters[fn], index)
				}
			}
			return true
		})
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
				retried := false
				for index, argument := range call.Args {
					protected := name == "store.RetryDeadlock"
					for _, target := range callees {
						protected = protected || retryParameters[target][index]
					}
					if protected && slices.Contains(graph.functionValue(argument), callee) {
						retried = true
					}
				}
				reverse[callee] = append(reverse[callee], incoming{fn, retried})
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for callee, edges := range reverse {
			if !returnsTx[callee] || !begins[callee] {
				continue
			}
			for _, edge := range edges {
				if !begins[edge.caller] {
					begins[edge.caller] = true
					changed = true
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

func TestBlockRetryProvenanceFollowsBeginsAndForwardedCallbacks(t *testing.T) {
	t.Parallel()
	graph := sourceInventoryLockGraph(t, map[string]string{
		"github.com/jackc/pgx/v5": `package pgx
type Tx interface{}
func Begin() Tx { return nil }
`,
		"control/store": `package store
import "github.com/jackc/pgx/v5"
func RetryDeadlock(write func(pgx.Tx)) { write(pgx.Begin()) }
`,
		"control/refs": `package refs
func PlanBlocks() {}
`,
		"control/docs": `package docs
import ("github.com/jackc/pgx/v5"; "control/store"; "control/refs")
func txFromContext() pgx.Tx { return nil }
func begin() pgx.Tx { return pgx.Begin() }
func joined() { _ = txFromContext(); refs.PlanBlocks() }
func unprotected() { _ = begin(); joined() }
func retryWrite(write func(pgx.Tx)) { store.RetryDeadlock(func(tx pgx.Tx) { write(tx) }) }
func retryWriteResult[T any](write func(pgx.Tx)) { store.RetryDeadlock(func(tx pgx.Tx) { write(tx) }) }
func mixed(write, after func(pgx.Tx)) {
	store.RetryDeadlock(func(tx pgx.Tx) { write(tx) })
	after(nil)
}
func alsoOutside(write func(pgx.Tx)) {
	store.RetryDeadlock(func(tx pgx.Tx) { write(tx) })
	write(nil)
}
func asynchronous(write func(pgx.Tx)) { store.RetryDeadlock(func(tx pgx.Tx) { go write(tx) }) }
func protected() { retryWrite(func(tx pgx.Tx) { joined() }) }
func protectedGeneric() { retryWriteResult[int](func(tx pgx.Tx) { joined() }) }
func unrelatedCallback() { _ = begin(); mixed(func(tx pgx.Tx) {}, func(tx pgx.Tx) { joined() }) }
func escapedCallback() { _ = begin(); alsoOutside(func(tx pgx.Tx) { joined() }) }
func asynchronousCallback() { _ = begin(); asynchronous(func(tx pgx.Tx) { joined() }) }
`,
	}, "control/docs")
	problems := blockRetryProblems(graph)
	unprotected := []string{"unprotected", "unrelatedCallback", "escapedCallback", "asynchronousCallback"}
	for _, name := range unprotected {
		if !slices.ContainsFunc(problems, func(problem string) bool { return strings.HasPrefix(problem, "docs."+name+":") }) {
			t.Errorf("missing unprotected %s: %v", name, problems)
		}
	}
	for _, problem := range problems {
		if !slices.ContainsFunc(unprotected, func(name string) bool { return strings.HasPrefix(problem, "docs."+name+":") }) {
			t.Errorf("joined or retry-protected work was classified as a transaction root: %s", problem)
		}
	}
}

func sourceInventoryFixture(t *testing.T, text string) sourcetest.Source {
	t.Helper()
	positions := token.NewFileSet()
	file, err := parser.ParseFile(positions, "source_inventory_control.go", text, 0)
	if err != nil {
		t.Fatal(err)
	}
	return sourcetest.Source{Path: "source_inventory_control.go", File: file, Positions: positions}
}

func TestFixtureRemovalTakesOnlyADirectCopiesOffStoreAsOff(t *testing.T) {
	t.Parallel()
	const removal = "Exec(ctx, `delete from graph_nodes where kind='issue'`)"
	for _, test := range []struct {
		name, body string
		problems   bool
	}{
		{"direct copies-off store", "db := storetest.OpenCopiesOff(t); db.Pool." + removal, false},
		{"ignored off argument", "world := newWorld(t, storetest.OpenCopiesOff(t)); reset, _ := world.database.Pool.Begin(ctx); reset." + removal, true},
		{"on store from an off receiver", "off := storetest.OpenCopiesOff(t); other := off.Peer(); other.Pool." + removal, true},
		{"copies-acting template", "db := storetest.OpenFrom(t, actingTemplate, migrate); db.Pool." + removal, true},
		{"unexecuted callback", "world := newWorld(t, func() { _ = storetest.OpenCopiesOff(t) }); world.database.Pool." + removal, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			source := sourceInventoryFixture(t, "package fixture; func reset() { "+test.body+" }")
			problems := fixtureRemovalProblems([]sourcetest.Source{source}, nil)
			if got := len(problems) != 0; got != test.problems {
				t.Errorf("fixture removal problems = %v, want finding=%t", problems, test.problems)
			}
		})
	}
	listed := sourceInventoryFixture(t, "package api; func TestTheFillSetsEachOldRowAndKeepsEachAnswer(t *testing.T) { "+
		"t.Run(\"the_reset_holds_the_switch_through_its_deletes\", func(t *testing.T) { reset."+removal+" }); "+
		"t.Run(\"another_subtest\", func(t *testing.T) { reset."+removal+" }) }")
	listed.Path = "internal/dispatch/api/rule_project_fill_test.go"
	problems := fixtureRemovalProblems([]sourcetest.Source{listed}, nil)
	if len(problems) != 1 || !strings.Contains(problems[0], "TestTheFillSetsEachOldRowAndKeepsEachAnswer/another_subtest:") {
		t.Errorf("a subtest-keyed reason must cover its own subtest alone: %v", problems)
	}
	for _, test := range []struct {
		sql      string
		problems bool
	}{
		{"update graph_nodes set project_key='ACME' where project_key is null", false},
		{"update graph_nodes set project_key=coalesce(graph_nodes.project_key, 'ACME')", false},
		{"update graph_nodes set project_key='ACME'", true},
		{"update graph_nodes set id='moved', project_key='ACME' where project_key is null", true},
	} {
		if got := removesProjectNode(test.sql); got != test.problems {
			t.Errorf("removesProjectNode(%q) = %t, want %t", test.sql, got, test.problems)
		}
	}
}

func TestGraphNodeWriterConstantsRetainEveryConsumer(t *testing.T) {
	t.Parallel()
	source := sourceInventoryFixture(t, `package graphstore
var nodeMove, keptCauseNodeMove = builds()
func queueNodes() { send(nodeMove); send(keptCauseNodeMove) }
func unreviewed() { send(nodeMove) }
`)
	source.Path = "internal/dispatch/graphstore/write.go"
	users := constantUsers(t, map[string]bool{
		"internal/dispatch/graphstore nodeMove":          true,
		"internal/dispatch/graphstore keptCauseNodeMove": true,
	}, []sourcetest.Source{source})
	statement := sourcetest.Statement{
		Path: source.Path, Value: "nodeMove, keptCauseNodeMove",
		SQL: "update graph_nodes set project_key=coalesce(graph_nodes.project_key, 'ACME')",
	}
	sites := projectStatementSites(statement, users)
	sourcetest.RequireControl(t, "a shared node move used by an unreviewed writer", graphNodeWriterProblems(statement, sites))
	delete(users, "internal/dispatch/graphstore nodeMove")
	sourcetest.RequireControl(t, "a node move whose consumer cannot be resolved", graphNodeWriterProblems(statement, projectStatementSites(statement, users)))
	users["internal/dispatch/graphstore nodeMove"] = []string{"internal/dispatch/graphstore/write.go queueNodes"}
	if problems := graphNodeWriterProblems(statement, projectStatementSites(statement, users)); len(problems) != 0 {
		t.Errorf("reviewed shared node move: %v", problems)
	}
	for _, test := range []struct {
		path, function, sql string
	}{
		{"append.go", "queueAppendStatement", "update graph_nodes set project_key=coalesce(graph_nodes.project_key, 'ACME')"},
		{"lens_row.go", "queueLensArtifactIDs", "update graph_nodes set project_key=coalesce(graph_nodes.project_key, 'ACME')"},
		{"project_repair.go", "blockNodeProjectRepair", "update graph_nodes set visibility='author'"},
	} {
		changed := sourcetest.Statement{Path: "internal/dispatch/graphstore/" + test.path, Function: test.function, SQL: test.sql}
		sourcetest.RequireControl(t, "a reviewed non-source writer changes a base project input", graphNodeProblems(changed))
	}
}

// graph_nodes has no cascade trigger (P12); every writer is reviewed, and each project-bearing
// insert/fill must lock and repair tuples in its own batch. Migration schema nodes carry none.
func graphNodeProblems(s sourcetest.Statement) []string {
	return graphNodeWriterProblems(s, []string{s.Site()})
}

func graphNodeWriterProblems(s sourcetest.Statement, sites []string) []string {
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
		"internal/dispatch/graphstore/arms.go nodeArm":                               "node INSERT arm; generated caused and uncaused forms are checked below",
		"internal/dispatch/graphstore/write.go queueNodes":                           "node insert and null-to-project fill; its ordered batch is checked below",
		"internal/dispatch/graphstore/scope.go FillScopes":                           "null-scope fill; its lock and repair are checked below",
		"internal/dispatch/graphstore/append.go queueAppendStatement":                "source_event only; node project lookups read kind, id and project_key, not the event mark",
		"internal/dispatch/graphstore/project_repair.go blockNodeProjectRepair":      "owner-run item-block copy repair after its owner node's insert/fill",
		"internal/dispatch/graphstore/lens_row.go queueLensArtifactIDs":              "lens attributes only under the issue owner lock; node project lookups read no attributes",
		"internal/dispatch/graphstore/graphseedtest/graphseedtest.go SeedAuthorOnly": "test-only seed inserts new nodes and updates only visibility, not a followed project input",
		"internal/dispatch/graphstore/graphseedtest/graphseedtest.go SeedSupertags":  "test-only supertag inserts hold no project",
	}
	for _, site := range sites {
		if reviewed[site] == "" {
			return []string{site + ": unreviewed graph_nodes writer from " + s.Site()}
		}
		var allowed []string
		switch site {
		case "internal/dispatch/graphstore/append.go queueAppendStatement":
			allowed = []string{"source_event"}
		case "internal/dispatch/graphstore/lens_row.go queueLensArtifactIDs":
			allowed = []string{"attributes"}
		case "internal/dispatch/graphstore/project_repair.go blockNodeProjectRepair":
			allowed = []string{"rule_project", "source_rule_project"}
		case "internal/dispatch/graphstore/graphseedtest/graphseedtest.go SeedAuthorOnly":
			allowed = []string{"visibility"}
		case "internal/dispatch/graphstore/graphseedtest/graphseedtest.go SeedSupertags":
			allowed = []string{}
		}
		if allowed != nil {
			for column := range columns {
				if !slices.Contains(allowed, column) {
					return []string{site + ": changes unreviewed graph_nodes." + column}
				}
			}
			if !strings.Contains(site, "/graphseedtest/") && regexp.MustCompile(`\binsert\s+into\s+(?:public\.)?graph_nodes\b`).MatchString(lower) {
				return []string{site + ": inserts graph_nodes outside its reviewed update-only statement"}
			}
		}
	}
	if columns["project_key"] && !fillsNullGraphProject(lower) {
		return []string{s.Site() + ": cannot classify project fill as null-to-project"}
	}
	if columns["parties"] && !(strings.Contains(lower, "coalesce(graph_nodes.parties") || strings.Contains(lower, "coalesce(incoming.parties, graph_nodes.parties)") || strings.Contains(lower, "graph_nodes.parties is null")) {
		return []string{s.Site() + ": cannot classify parties update"}
	}
	return nil
}
func everyGraphNodesWriteKeepsItsTuplesCopies(t *testing.T, inventory *ruleProjectInventory) {
	projectControl(t, "deletesGraphNode", graphNodeProblems)
	projectControl(t, "insertsProjectNode", graphNodeProblems)
	projectControl(t, "movesGraphProject", graphNodeProblems)
	var statements []sourcetest.Statement
	names := map[string]bool{}
	for statement := range projectStatements(t, true) {
		statements = append(statements, statement)
		if statement.Function == "" {
			for _, name := range strings.Split(statement.Value, ", ") {
				names[filepath.ToSlash(filepath.Dir(statement.Path))+" "+name] = true
			}
		}
	}
	users := constantUsers(t, names, sourceFacts(t).sources)
	for _, statement := range statements {
		reportProjectProblems(t, graphNodeWriterProblems(statement, projectStatementSites(statement, users)))
	}
	graph := copyLockGraph(t)
	intervalLocks := false
	for _, function := range inventory.head.functions {
		if function.name == "dispatch_rule_project_lock_interval" {
			intervalLocks = graphNodeIntervalLocks(function)
			weakened := function
			weakened.source = strings.ReplaceAll(function.source, "for update of held", "for no key update of held")
			if graphNodeIntervalLocks(weakened) {
				t.Error("the interval-lock review accepts a hook without the incoming FOR UPDATE upgrade")
			}
			for _, operand := range []string{"child.kind", "child.id", "held.kind", "held.id", "lower_kind", "lower_id", "upper_kind", "upper_id"} {
				control := function
				control.source = strings.ReplaceAll(function.source, operand+` collate "C"`, operand+` collate "default"`)
				if control.source == function.source || graphNodeIntervalLocks(control) {
					t.Errorf("the interval-lock review accepts non-C operand %s", operand)
				}
			}
		}
	}
	if !intervalLocks {
		t.Error("the reviewed interval hook has no ordered FOR UPDATE of public.graph_nodes")
	}
	for _, name := range []string{"graphstore.queueNodes", "graphstore.FillScopes"} {
		fn := graph.named[name]
		if fn == nil {
			t.Errorf("reviewed graph node writer %s is missing", name)
			continue
		}
		for _, keepsCause := range []bool{false, true} {
			reportProjectProblems(t, graphNodeBatchProblems(name, graphNodeBatchSQL(t, name, "project", keepsCause), intervalLocks))
		}
	}
	control := parseRuleProjectFixture(t, "graphstore_control.go.txt")
	for _, decl := range control.File.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
			sourcetest.RequireControl(t, "project fill without tuple repair", graphNodeBatchProblems(fn.Name.Name, sourcetest.SQLStatementsIn(fn.Body, "graphstore", nil), intervalLocks))
		}
	}
	upgradeControl := []string{
		`insert into graph_nodes (kind, id, project_key) select kind, id, project_key from incoming where public.dispatch_rule_project_lock_interval(kinds, ids, projects, parties, null, null, kind, id)`,
		`update graph_nodes set project_key = coalesce(graph_nodes.project_key, incoming.project_key) from incoming where graph_nodes.kind = incoming.kind and graph_nodes.id = incoming.id`,
		`update graph_tuples set from_rule_project = null`,
	}
	sourcetest.RequireControl(t, "interval call without a reviewed FOR UPDATE upgrade", graphNodeBatchProblems("missing upgrade", upgradeControl, false))
	withoutHook := slices.Clone(upgradeControl)
	withoutHook[0] = `insert into graph_nodes (kind, id, project_key) select kind, id, project_key from incoming`
	sourcetest.RequireControl(t, "project fill without a preceding interval call", graphNodeBatchProblems("missing interval call", withoutHook, intervalLocks))
	if problems := graphNodeBatchProblems("reviewed interval call", upgradeControl, intervalLocks); len(problems) != 0 {
		reportProjectProblems(t, problems)
	}
	who := model.Actor{Kind: "user", ID: "alice"}
	node := graphstore.IssueNode("COPY-1", "COPY", who, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	arms, _, err := graphstore.WriteArms(1, []graphstore.Node{node}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	reportProjectProblems(t, graphNodeArmProblems("WriteArms", arms, intervalLocks))
	arms, _, _, err = graphstore.WriteArmsUncaused(1, []graphstore.Node{node}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	reportProjectProblems(t, graphNodeArmProblems("WriteArmsUncaused", arms, intervalLocks))
}

func graphNodeBatchSQL(t *testing.T, name, scope string, keepsCause bool) []string {
	t.Helper()
	who := model.Actor{Kind: "user", ID: "alice"}
	node := graphstore.IssueNode("COPY-1", "COPY", who, time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	node.KeepsCause = keepsCause
	switch scope {
	case "":
		node.Project = ""
	case "parties":
		node.Project, node.Parties = "", []string{graphstore.PartyPerson("alice")}
	}
	statements := explaintest.BatchedBy(t, func(tx pgx.Tx) error {
		switch name {
		case "graphstore.queueNodes":
			return graphstore.Write(context.Background(), tx, []graphstore.Node{node}, nil)
		case "graphstore.FillScopes":
			_, err := graphstore.FillScopes(context.Background(), tx, []graphstore.Scope{{
				Kind: node.Kind, ID: node.ID, Project: node.Project, Parties: node.Parties,
			}})
			return err
		default:
			return fmt.Errorf("unreviewed graph node batch %s", name)
		}
	})
	sql := make([]string, len(statements))
	for index, statement := range statements {
		sql[index] = sourcetest.SQLWhitespace.ReplaceAllString(strings.ToLower(statement.SQL), " ")
	}
	return sql
}

func graphNodeIntervalLocks(function catalogFunction) bool {
	if function.name != "dispatch_rule_project_lock_interval" || !function.definer || function.language != "plpgsql" {
		return false
	}
	lock := regexp.MustCompile(`(?is)\bperform\s+(1\s+from\s+\(.*?\)\s+locked)\s*;`).FindStringSubmatch(function.source)
	if len(lock) != 2 {
		return false
	}
	tree, err := sourcetest.ParseSQL("select " + lock[1])
	if err != nil {
		return false
	}
	var ranges []*pg.Node
	for _, alias := range []string{"child", "held"} {
		for _, bound := range []struct{ name, comparison string }{{"lower", ">"}, {"upper", "<="}} {
			expected, err := sourcetest.ParseSQL(fmt.Sprintf(`select 1 where
				%s_kind is null or (%s.kind collate "C", %s.id collate "C") %s
				(%s_kind collate "C", %s_id collate "C")`,
				bound.name, alias, alias, bound.comparison, bound.name, bound.name))
			if err != nil {
				return false
			}
			ranges = append(ranges, expected.GetStmts()[0].GetStmt().GetSelectStmt().GetWhereClause())
		}
	}
	matched := make([]bool, len(ranges))
	found := false
	sourcetest.WalkSQL(tree.ProtoReflect(), func(message protoreflect.Message) {
		if expression, ok := message.Interface().(*pg.Node); ok {
			for index, expected := range ranges {
				matched[index] = matched[index] || lookupRepairTreesEqual(expression.ProtoReflect(), expected.ProtoReflect())
			}
		}
		query, ok := message.Interface().(*pg.SelectStmt)
		if !ok || len(query.GetSortClause()) != 2 {
			return
		}
		held := false
		for _, from := range query.GetFromClause() {
			sourcetest.WalkSQL(from.ProtoReflect(), func(message protoreflect.Message) {
				if table, ok := message.Interface().(*pg.RangeVar); ok {
					held = held || table.GetSchemaname() == "public" && table.GetRelname() == "graph_nodes" && table.GetAlias().GetAliasname() == "held"
				}
			})
		}
		if !held {
			return
		}
		for index, column := range []string{"kind", "id"} {
			order := query.GetSortClause()[index].GetSortBy()
			collation := order.GetNode().GetCollateClause()
			names := collation.GetCollname()
			fields := collation.GetArg().GetColumnRef().GetFields()
			if len(names) != 1 || names[0].GetString_().GetSval() != "C" ||
				len(fields) != 2 || fields[0].GetString_().GetSval() != "held" || fields[1].GetString_().GetSval() != column ||
				order.GetSortbyNulls() != pg.SortByNulls_SORTBY_NULLS_DEFAULT ||
				(order.GetSortbyDir() != pg.SortByDir_SORTBY_DEFAULT && order.GetSortbyDir() != pg.SortByDir_SORTBY_ASC) {
				return
			}
		}
		for _, clause := range query.GetLockingClause() {
			lock := clause.GetLockingClause()
			if lock.GetStrength() != pg.LockClauseStrength_LCS_FORUPDATE || lock.GetWaitPolicy() != pg.LockWaitPolicy_LockWaitBlock {
				continue
			}
			for _, relation := range lock.GetLockedRels() {
				found = found || relation.GetRangeVar().GetRelname() == "held"
			}
		}
	})
	return found && !slices.Contains(matched, false)
}

func graphNodeInsertCallsInterval(sql string) bool {
	tree, err := sourcetest.ParseSQL(sql)
	if err != nil {
		return false
	}
	found := false
	sourcetest.WalkSQL(tree.ProtoReflect(), func(message protoreflect.Message) {
		insert, ok := message.Interface().(*pg.InsertStmt)
		if !ok || insert.GetRelation().GetRelname() != "graph_nodes" || insert.GetSelectStmt() == nil {
			return
		}
		sourcetest.WalkSQL(insert.GetSelectStmt().ProtoReflect(), func(message protoreflect.Message) {
			if call, ok := message.Interface().(*pg.FuncCall); ok {
				name := call.GetFuncname()
				found = found || len(name) == 2 && name[0].GetString_().GetSval() == "public" &&
					name[1].GetString_().GetSval() == "dispatch_rule_project_lock_interval"
			}
		})
	})
	return found
}

func graphNodeBatchProblems(name string, statements []string, intervalLocks bool) []string {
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
				if intervalLocks && graphNodeInsertCallsInterval(before) {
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
func graphNodeArmProblems(name, arms string, intervalLocks bool) []string {
	tree, err := sourcetest.ParseSQL("with " + arms + " select 1")
	if err != nil {
		return []string{name + ": generated arms do not parse: " + err.Error()}
	}
	if !intervalLocks || !graphNodeInsertCallsInterval("with "+arms+" select 1") {
		return []string{name + ": scoped node arm has no reviewed interval FOR UPDATE"}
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

// Marks retain the search row; both writers must remain ordered by the document's owner or room.
func everyDocumentSearchAndMarkWriterHoldsTheOwnerOrRoomLock(t *testing.T, _ *ruleProjectInventory) {
	tables := map[string]bool{"document_search": true, "artifact_deletions": true}
	fixture := parseRuleProjectFixture(t, "cleared_writer_control.go.txt")
	sourcetest.RequireControl(t, "FillDocumentSearch without room locks", clearedWriterProblems([]sourcetest.Source{fixture}, nil, tables, nil))
	t.Run("forwarded_error_flow", testClearedWriterErrorFlow)
	t.Run("row_source_flow", testClearedWriterRowFlow)
	t.Run("mark_mutations", testClearedWriterMarkMutations)
	t.Run("boolean_success", testClearedWriterBooleanFlow)
	t.Run("control_flow", testClearedWriterControlFlow)
	reportProjectProblems(t, clearedWriterProblems(sourceFacts(t).sources, sourceFacts(t).constants, tables, nil, copyLockGraph(t)))
}

// A document's delete and restore only change its mark. A physical delete would reintroduce
// copy cascades that the former pre-clear protocol, no longer a production writer, prevented.
func noStatementDeletesADocument(t *testing.T, _ *ruleProjectInventory) {
	judge := func(s sourcetest.Statement) []string {
		writes, err := sourcetest.MutationTargets(s.SQL)
		if err != nil {
			return nil
		}
		for _, write := range writes {
			if write.Kind == "delete" && write.Table == "artifacts" {
				return []string{s.Site() + ": physically deletes a retained document: " + s.SQL}
			}
		}
		return nil
	}
	sourcetest.RequireControl(t, "physical document delete", judge(sourcetest.Statement{SQL: "with removed as (delete from artifacts where id = $1) select 1"}))
	for s := range projectStatements(t, false) {
		reportProjectProblems(t, judge(s))
	}
}

func testClearedWriterErrorFlow(t *testing.T) {
	t.Helper()
	for _, control := range []struct {
		name, wrapper, guard string
		problems             bool
	}{
		{"forwarded error", "_, err := readResult(); return err", "if err := s.check(skip); err != nil { return err }", false},
		{"checked wrapper", "_, err := readResult(); if err != nil { return err }; return nil", "if err := s.check(skip); err != nil { return err }", false},
		{"direct return", "return readError()", "if err := s.check(skip); err != nil { return err }", false},
		{"aliased error", "_, err := readResult(); forwarded := err; return forwarded", "if err := s.check(skip); err != nil { return err }", false},
		{"declared error", "var value, err = readResult(); _ = value; return err", "if err := s.check(skip); err != nil { return err }", false},
		{"shadowed error", "_, err := readResult(); { err := probe(); if err != nil { return err } }; return err", "if err := s.check(skip); err != nil { return err }", false},
		{"inverted guard", "_, err := readResult(); return err", "err := s.check(skip); if nil != err { return err }", false},
		{"switch guard", "_, err := readResult(); return err", "switch err := s.check(skip); { case err != nil: return err }", false},
		{"sentinel refusals before lock", "if skip { return refused }; if !skip { err := refused; return err }; _, err := readResult(); return err", "if err := s.check(skip); err != nil { return err }", false},
		{"reassigned sentinel before lock", "if skip { return reassigned }; _, err := readResult(); return err", "if err := s.check(skip); err != nil { return err }", true},
		{"address-taken sentinel before lock", "if skip { return exposed }; _, err := readResult(); return err", "if err := s.check(skip); err != nil { return err }", true},
		{"custom sentinel before lock", "if skip { return customRefusal }; _, err := readResult(); return err", "if err := s.check(skip); err != nil { return err }", true},
		{"zero sentinel before lock", "if skip { return unset }; _, err := readResult(); return err", "if err := s.check(skip); err != nil { return err }", true},
		{"field error before lock", "if skip { return service{}.err }; _, err := readResult(); return err", "if err := s.check(skip); err != nil { return err }", true},
		{"qualified sentinel before lock", "if skip { return errors.Refused }; _, err := readResult(); return err", "if err := s.check(skip); err != nil { return err }", false},
		{"qualified error before lock", "if skip { return errors.MaybeNil }; _, err := readResult(); return err", "if err := s.check(skip); err != nil { return err }", true},
		{"stdlib refusals before lock", "if skip { return errors.New(\"refused\") }; if !skip { err := fmt.Errorf(\"refused\"); return err }; _, err := readResult(); return err", "if err := s.check(skip); err != nil { return err }", false},
		{"ignored wrapper error", "_, _ = readResult(); return nil", "if err := s.check(skip); err != nil { return err }", true},
		{"ignored caller error", "_, err := readResult(); return err", "_ = s.check(skip)", true},
		{"overwritten error", "_, err := readResult(); err = probe(); return err", "if err := s.check(skip); err != nil { return err }", true},
		{"overwritten with nil", "_, err := readResult(); err = nil; return err", "if err := s.check(skip); err != nil { return err }", true},
		{"overwritten in loop", "_, err := readResult(); for skip { err = probe(); break }; return err", "if err := s.check(skip); err != nil { return err }", true},
		{"overwritten in range", "_, err := readResult(); for range []bool{skip} { err = probe() }; return err", "if err := s.check(skip); err != nil { return err }", true},
		{"unbound error", "_, _ = readResult(); var err error; return err", "if err := s.check(skip); err != nil { return err }", true},
		{"non-nil branch", "_, err := readResult(); return err", "if err := s.check(skip); err == nil { return nil }", true},
		{"non-nil wrapper branch", "_, err := readResult(); if err != nil { return nil }; return err", "if err := s.check(skip); err != nil { return err }", true},
		{"nil before lock", "if skip { return nil }; _, err := readResult(); return err", "if err := s.check(skip); err != nil { return err }", true},
		{"unbound nil before lock", "if skip { var err error; return err }; _, err := readResult(); return err", "if err := s.check(skip); err != nil { return err }", true},
		{"custom New before lock", "if skip { return New() }; _, err := readResult(); return err", "if err := s.check(skip); err != nil { return err }", true},
		{"custom Errorf before lock", "if skip { err := Errorf(\"refused\"); return err }; _, err := readResult(); return err", "if err := s.check(skip); err != nil { return err }", true},
		{"custom New declared before lock", "if skip { var err = New(); return err }; _, err := readResult(); return err", "if err := s.check(skip); err != nil { return err }", true},
		{"unchecked alternative", "_, err := readResult(); return err", "if err := s.check(skip); err != nil && !skip { return err }", true},
		{"one unlocked branch", "var err error; if skip { _, err = readResult() } else { err = probe() }; return err", "if err := s.check(skip); err != nil { return err }", true},
		{"one unlocked callee", "read := readResult; if skip { read = unlockedResult }; _, err := read(); return err", "if err := s.check(skip); err != nil { return err }", true},
		{"new transaction", "_, err := readResult(); return err", "if err := s.check(skip); err != nil { return err }; _, _ = store.Begin()", true},
		{"pending error across begin", "_, err := readResult(); return err", "err := s.check(skip); _, _ = store.Begin(); if err != nil { return err }", true},
		{"committed callback", "_, err := readResult(); return err", "if err := store.BeginFunc(func() error { return s.check(skip) }); err != nil { return err }", true},
	} {
		t.Run(control.name, func(t *testing.T) {
			graph := sourceInventoryLockGraph(t, map[string]string{
				"errors": `package errors
type failure struct{ text string }
func (f *failure) Error() string { return f.text }
func New(text string) error { return &failure{text} }
var MaybeNil error
var Refused = New("refused")
`,
				"fmt": `package fmt
import "errors"
func Errorf(format string, args ...any) error { return errors.New(format) }
`,
				"control/store": `package store
func LockOwnerAndRead() error { return nil }
func Begin() (int, error) { return 0, nil }
func BeginFunc(write func() error) error { return write() }
`,
				"control/api": `package api
import ("control/store"; "errors"; "fmt")
var refusals = []error{errors.New("refused"), fmt.Errorf("refused")}
var refused, reassigned, exposed = errors.New("refused"), errors.New("refused"), errors.New("refused")
var exposedAt = &exposed
var customRefusal = New()
var unset error
func reset() { reassigned = nil }
type service struct{ err error }
func readResult() (int, error) {
	if err := store.LockOwnerAndRead(); err != nil { return 0, err }
	return 1, nil
}
func readError() error { _, err := readResult(); return err }
func unlockedResult() (int, error) { return 0, nil }
func probe() error { return nil }
func New() error { return nil }
func Errorf(format string) error { return nil }
func (service) check(skip bool) error { ` + control.wrapper + ` }
func write(sql string) {}
func run(skip bool) error {
	s := service{}
	return func() error {
		` + control.guard + `
		write("insert into document_search (artifact_id) values ('document')")
		return nil
	}()
}
`,
			}, "control/api")
			problems := clearedWriterProblems(graph.sources, nil, map[string]bool{"document_search": true}, nil, graph)
			if got := len(problems) != 0; got != control.problems {
				t.Errorf("cleared writer problems = %v, want finding=%t", problems, control.problems)
			}
		})
	}
}

func TestClearedWriterMarkAndBooleanProof(t *testing.T) {
	t.Parallel()
	t.Run("mark_mutations", testClearedWriterMarkMutations)
	t.Run("boolean_success", testClearedWriterBooleanFlow)
	t.Run("control_flow", testClearedWriterControlFlow)
}

func testClearedWriterMarkMutations(t *testing.T) {
	t.Helper()
	for _, mutation := range []struct{ name, sql string }{
		{"alias insert", "insert into artifact_deletions as d (artifact_id, deleted_at) values ($1, now())"},
		{"alias upsert", "insert into artifact_deletions as d (artifact_id, delete_count) select id, 1 from artifacts where id = $1 on conflict (artifact_id) do update set delete_count = d.delete_count + 1"},
		{"restore", "update artifact_deletions d set deleted_at = null, deleted_by = null where d.artifact_id = $1"},
		{"delete", "delete from artifact_deletions d where d.artifact_id = $1"},
		{"parent change", "update artifact_deletions d set artifact_id = $2 where d.artifact_id = $1"},
		{"nested delete", "with cleared as (delete from public.artifact_deletions where artifact_id = $1) select 1"},
	} {
		for _, held := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/locked_%t", mutation.name, held), func(t *testing.T) {
				lock := ""
				if held {
					lock = "if err := store.LockOwners(); err != nil { return err };"
				}
				graph := sourceInventoryLockGraph(t, map[string]string{
					"control/store": "package store; func LockOwners() error { return nil }",
					"control/api": `package api
import "control/store"
var _ = store.LockOwners
func write(sql string) {}
func run() error { ` + lock + ` write(` + strconv.Quote(mutation.sql) + `); return nil }
`,
				}, "control/api")
				problems := clearedWriterProblems(graph.sources, nil, map[string]bool{"artifact_deletions": true}, nil, graph)
				if got := len(problems) > 0; got != !held {
					t.Errorf("mark mutation findings = %v, want finding=%t", problems, !held)
				}
			})
		}
	}
}

func testClearedWriterBooleanFlow(t *testing.T) {
	t.Helper()
	const locked = "if err := store.LockOwners(); err != nil { return false, err }; return true, nil"
	const mayRefuse = "if skip { return false, nil }; " + locked
	const guarded = "ok, err := acquire(skip); if err != nil { return err }; if !ok { return nil };"
	for _, control := range []struct {
		name, signature, body, guard, extra string
		problems                            bool
	}{
		{"guarded true", "(bool, error)", mayRefuse, guarded, "", false},
		{"nil error alone", "(bool, error)", mayRefuse, "_, err := acquire(skip); if err != nil { return err };", "", true},
		{"false nil is not success", "(bool, error)", "return false, nil", "_, err := acquire(skip); if err != nil { return err };", "", true},
		{"unlocked true", "(bool, error)", "return true, nil", guarded, "", true},
		{"ignored owner error", "(bool, error)", "_ = store.LockOwners(); return true, nil", guarded, "", true},
		{"early unlocked true", "(bool, error)", "if skip { return true, nil }; " + locked, guarded, "", true},
		{"ignored boolean", "(bool, error)", mayRefuse, "_, _ = acquire(skip);", "", true},
		{"ignored error with proved true", "(bool, error)", mayRefuse, "ok, _ := acquire(skip); if !ok { return nil };", "", false},
		{"sibling guard", "(bool, error)", mayRefuse, "ok, err := acquire(skip); if err != nil { return err }; if ok {};", "", true},
		{"partial refusal guard", "(bool, error)", mayRefuse, "ok, err := acquire(skip); if err != nil { return err }; if !ok && skip { return nil };", "", true},
		{"false branch", "(bool, error)", mayRefuse, "ok, err := acquire(skip); if err != nil { return err }; if ok { return nil };", "", true},
		{"combined refusal", "(bool, error)", mayRefuse, "ok, err := acquire(skip); if err != nil || !ok { return err };", "", false},
		{"boolean equality", "(bool, error)", mayRefuse, "ok, err := acquire(skip); if err != nil { return err }; if ok == false { return nil };", "", false},
		{"reversed boolean inequality", "(bool, error)", mayRefuse, "ok, err := acquire(skip); if err != nil { return err }; if true != ok { return nil };", "", false},
		{"aliased boolean", "(bool, error)", mayRefuse, "ok, err := acquire(skip); if err != nil { return err }; admitted := ok; if !admitted { return nil };", "", false},
		{"overwritten boolean", "(bool, error)", mayRefuse, "ok, err := acquire(skip); if err != nil { return err }; ok = skip; if !ok { return nil };", "", true},
		{"loop overwrite", "(bool, error)", mayRefuse, "ok, err := acquire(skip); if err != nil { return err }; for skip { ok = skip; break }; if !ok { return nil };", "", true},
		{"captured overwrite", "(bool, error)", mayRefuse, "ok, err := acquire(skip); if err != nil { return err }; func() { ok = skip }(); if !ok { return nil };", "", true},
		{"addressed boolean", "(bool, error)", mayRefuse, "ok, err := acquire(skip); if err != nil { return err }; touch(&ok); if !ok { return nil };", "func touch(ok *bool) { *ok = true }", true},
		{"new transaction", "(bool, error)", mayRefuse, "ok, err := acquire(skip); if err != nil { return err }; _, _ = store.Begin(); if !ok { return nil };", "", true},
		{"direct boolean", "bool", "if skip { return false }; if err := store.LockOwners(); err != nil { return false }; return true", "if !acquire(skip) { return nil };", "", false},
		{"direct unlocked boolean", "bool", "return true", "if !acquire(skip) { return nil };", "", true},
		{"last tuple boolean", "(int, bool, bool)", "if skip { return 0, false, false }; if err := store.LockOwners(); err != nil { return 0, false, false }; return 1, false, true", "_, _, ok := acquire(skip); if !ok { return nil };", "", false},
		{"unrelated tuple boolean", "(int, bool, bool)", "if skip { return 0, false, false }; if err := store.LockOwners(); err != nil { return 0, false, false }; return 1, false, true", "_, ok, _ := acquire(skip); if ok { return nil };", "", true},
		{"returned boolean variable", "(bool, error)", "ok := false; if !skip { if err := store.LockOwners(); err != nil { return false, err }; ok = true }; return ok, nil", guarded, "", false},
		{"forwarded tuple", "(bool, error)", "return inner(skip)", guarded, "func inner(skip bool) (bool, error) { " + mayRefuse + " }", false},
		{"unlocked alternative callee", "(bool, error)", mayRefuse, "read := acquire; if skip { read = unlocked }; ok, err := read(skip); if err != nil { return err }; if !ok { return nil };", "func unlocked(bool) (bool, error) { return true, nil }", true},
		{"deferred named boolean", "(ok bool, err error)", "defer func() { ok = true }(); " + mayRefuse, guarded, "", true},
		{"loop success", "(int, bool)", "if skip { return 0, false }; for range 3 { if err := store.LockOwners(); err != nil { return 0, false }; return 1, true }; return 0, false", "_, ok := acquire(skip); if !ok { return nil };", "", false},
		{"guarded named boolean", "(ok bool)", "if skip { return false }; if err := store.LockOwners(); err != nil { return false }; ok = true; return", "if !acquire(skip) { return nil };", "", false},
		{"ignored named boolean", "(ok bool)", "if skip { return false }; if err := store.LockOwners(); err != nil { return false }; ok = true; return", "_ = acquire(skip);", "", true},
		{"forwarded direct boolean", "bool", "return inner(skip)", "if !acquire(skip) { return nil };", "func inner(skip bool) bool { if skip { return false }; if err := store.LockOwners(); err != nil { return false }; return true }", false},
		{"empty loop cannot grant", "(bool, error)", "for range []int{} { if err := store.LockOwners(); err != nil { return false, err } }; return true, nil", guarded, "", true},
	} {
		t.Run(control.name, func(t *testing.T) {
			graph := sourceInventoryLockGraph(t, map[string]string{
				"control/store": `package store
func LockOwners() error { return nil }
func Begin() (int, error) { return 0, nil }
`,
				"control/api": `package api
import "control/store"
var _ = store.LockOwners
func acquire(skip bool) ` + control.signature + ` { ` + control.body + ` }
` + control.extra + `
func write(sql string) {}
func run(skip bool) error {
	` + control.guard + `
	write("insert into artifact_deletions as d (artifact_id) values ('document')")
	return nil
}
`,
			}, "control/api")
			problems := clearedWriterProblems(graph.sources, nil, map[string]bool{"artifact_deletions": true}, nil, graph)
			if got := len(problems) > 0; got != control.problems {
				t.Errorf("boolean-success findings = %v, want finding=%t", problems, control.problems)
			}
		})
	}
}

func testClearedWriterControlFlow(t *testing.T) {
	t.Helper()
	for _, table := range []string{"document_search", "artifact_deletions"} {
		t.Run(table, func(t *testing.T) {
			statement := "insert into " + table + " (artifact_id) values ('document')"
			for _, control := range []struct {
				name, source string
				problems     bool
			}{
				{"straight line lock", `
func run() error {
	if err := store.LockOwners(); err != nil { return err }
	WRITE
	return nil
}`, false},
				{"forward goto bypasses lock", `
func run() error {
	goto send
	if err := store.LockOwners(); err != nil { return err }
send:
	WRITE
	return nil
}`, true},
				{"forward goto reaches writer after return", `
func run() error {
	goto send
	return nil
send:
	WRITE
	return nil
}`, true},
				{"checked helper holds lock", `
func acquire() error {
	if err := store.LockOwners(); err != nil { return err }
	return nil
}
func run() error {
	if err := acquire(); err != nil { return err }
	WRITE
	return nil
}`, false},
				{"helper goto bypasses lock", `
func acquire() error {
	goto done
	if err := store.LockOwners(); err != nil { return err }
done:
	return nil
}
func run() error {
	if err := acquire(); err != nil { return err }
	WRITE
	return nil
}`, true},
				{"helper goto grants no boolean lock", `
func acquire() (bool, error) {
	goto done
	if err := store.LockOwners(); err != nil { return false, err }
done:
	return true, nil
}
func run() error {
	ok, err := acquire()
	if err != nil || !ok { return err }
	WRITE
	return nil
}`, true},
				{"goroutine writer has no lock", `
func delayed() error { WRITE; return nil }
func run() error { go delayed(); return nil }
`, true},
				{"goroutine writer holds own lock", `
func delayed() error {
	if err := store.LockOwners(); err != nil { return err }
	WRITE
	return nil
}
func run() error { go delayed(); return nil }
`, false},
				{"deferred writer has no lock", `
func delayed() error { WRITE; return nil }
func run() error { defer delayed(); return nil }
`, true},
				{"deferred writer holds own lock", `
func delayed() error {
	if err := store.LockOwners(); err != nil { return err }
	WRITE
	return nil
}
func run() error { defer delayed(); return nil }
`, false},
				{"goroutine cannot borrow caller lock", `
func delayed() error { WRITE; return nil }
func run() error {
	if err := store.LockOwners(); err != nil { return err }
	go delayed()
	return nil
}`, true},
				{"deferred invocation cannot borrow caller lock", `
func delayed() error { WRITE; return nil }
func run() error {
	if err := store.LockOwners(); err != nil { return err }
	defer delayed()
	return nil
}`, true},
				{"goroutine lock grants nothing to caller", `
func acquire() error {
	if err := store.LockOwners(); err != nil { return err }
	return nil
}
func run() error { go acquire(); WRITE; return nil }
`, true},
				{"deferred lock grants nothing to caller", `
func acquire() error {
	if err := store.LockOwners(); err != nil { return err }
	return nil
}
func run() error { defer acquire(); WRITE; return nil }
`, true},
				{"delayed boolean carries no caller lock", `
func acquire() (bool, error) {
	if err := store.LockOwners(); err != nil { return false, err }
	return true, nil
}
func delayed(ok bool) error {
	if !ok { return nil }
	WRITE
	return nil
}
func run() error {
	ok, err := acquire()
	if err != nil { return err }
	go delayed(ok)
	return nil
}`, true},
				{"goroutine operand runs under caller lock", `
func argument() int { WRITE; return 0 }
func delayed(int) {}
func run() error {
	if err := store.LockOwners(); err != nil { return err }
	go delayed(argument())
	return nil
}`, false},
				{"deferred operand runs under caller lock", `
func argument() int { WRITE; return 0 }
func delayed(int) {}
func run() error {
	if err := store.LockOwners(); err != nil { return err }
	defer delayed(argument())
	return nil
}`, false},
				{"type switch grants no unchecked branch lock", `
func run(value any) error {
	switch value.(type) {
	case string:
		if err := store.LockOwners(); err != nil { return err }
	default:
		WRITE
	}
	return nil
}`, true},
				{"select grants no unchecked branch lock", `
func run(ready <-chan bool) error {
	select {
	case <-ready:
		if err := store.LockOwners(); err != nil { return err }
	default:
		WRITE
	}
	return nil
}`, true},
			} {
				t.Run(control.name, func(t *testing.T) {
					source := strings.ReplaceAll(control.source, "WRITE", "write("+strconv.Quote(statement)+")")
					graph := sourceInventoryLockGraph(t, map[string]string{
						"control/store": `package store
func LockOwners() error { return nil }
`,
						"control/api": `package api
import "control/store"
var _ = store.LockOwners
func write(sql string) {}
` + source,
					}, "control/api")
					problems := clearedWriterProblems(graph.sources, nil, map[string]bool{table: true}, nil, graph)
					if got := len(problems) != 0; got != control.problems {
						t.Errorf("source lock findings = %v, want finding=%t", problems, control.problems)
					}
				})
			}
		})
	}
}

func testClearedWriterRowFlow(t *testing.T) {
	t.Helper()
	const artifactRows = "delete from refs where from_kind = 'artifact' and from_id = $1"
	rowProblems := func(t *testing.T, code string, removal ...string) []string {
		t.Helper()
		graph := sourceInventoryLockGraph(t, map[string]string{
			"control/store": `package store
type Batch struct{}
func (b *Batch) Queue(label, sql string, args ...any) {}
func RunWrite(write func(*Batch) error) error { return write(&Batch{}) }
func QueueAsOwner(b *Batch, queue func(*Batch)) { queue(b) }
`,
			"control/api": `package api
import "control/store"
type kind string
const (
	message kind = "message"
	artifact kind = "artifact"
)
type replacement struct{ fromKind, fromID string }
type repair struct {
	kind kind
	owed bool
	refs replacement
}
func planReplace(fromKind, fromID string) (replacement, error) {
	return replacement{fromKind: fromKind, fromID: fromID}, nil
}
func plan(k kind, id string) (repair, error) {
	r := repair{kind: k, owed: true}
	var err error
	if r.refs, err = planReplace(string(k), id); err != nil {
		return repair{}, err
	}
	return r, nil
}
func (r replacement) queue(b *store.Batch) {
	store.QueueAsOwner(b, func(b *store.Batch) {
		b.Queue("write reference", "insert into refs (from_kind, from_id) select $1, $2", r.fromKind, r.fromID)
	})
}
func (r repair) write() error {
	if !r.owed {
		return nil
	}
	return store.RunWrite(func(b *store.Batch) error {
		r.refs.queue(b)
		return nil
	})
}
func retarget(r *repair) { r.refs.fromKind = string(artifact) }
func sharedMessagePath(id string) error {
	r, err := plan(message, id)
	if err != nil { return err }
	return r.write()
}
` + code,
		}, "control/api")
		tables := map[string]bool{"refs": true}
		return clearedWriterProblems(graph.sources, nil, tables, clearedRowFilters(removal, tables), graph)
	}
	for _, control := range []struct {
		name, run string
		removal   []string
		problems  bool
	}{
		{"message source", "r, err := plan(message, id); if err != nil { return err }; return r.write()", []string{artifactRows}, false},
		{"artifact source", "r, err := plan(artifact, id); if err != nil { return err }; return r.write()", []string{artifactRows}, true},
		{"mixed source", "k := message; if skip { k = artifact }; r, err := plan(k, id); if err != nil { return err }; return r.write()", []string{artifactRows}, true},
		{"unknown source", "r, err := plan(given, id); if err != nil { return err }; return r.write()", []string{artifactRows}, true},
		{"zero or message source", "var r repair; if skip { r, _ = plan(message, id) }; return r.write()", []string{artifactRows}, false},
		{"captured message source", "r, err := plan(message, id); if err != nil { return err }; write := func() error { return r.write() }; return write()", []string{artifactRows}, false},
		{"removal without row literal", "r, err := plan(message, id); if err != nil { return err }; return r.write()", []string{"delete from refs where from_id = $1"}, true},
		{"second removal of message rows", "r, err := plan(message, id); if err != nil { return err }; return r.write()", []string{artifactRows, "delete from refs where from_kind = 'message'"}, true},
		{"removal restricted through its alias", "r, err := plan(message, id); if err != nil { return err }; return r.write()", []string{"delete from refs r using sources s where r.from_kind = 'artifact' and r.from_id = s.id"}, false},
		{"removal restricted by a USING relation", "r, err := plan(message, id); if err != nil { return err }; return r.write()", []string{"delete from refs using sources s where s.from_kind = 'artifact' and refs.from_id = s.id"}, true},
		{"unqualified column beside a USING relation", "r, err := plan(message, id); if err != nil { return err }; return r.write()", []string{"delete from refs using sources where from_kind = 'artifact'"}, true},
		{"literal message row", "return store.RunWrite(func(b *store.Batch) error { b.Queue(\"write\", \"insert into refs (from_kind, from_id) values ('message', $1)\", id); return nil })", []string{artifactRows}, false},
		{"literal artifact row", "return store.RunWrite(func(b *store.Batch) error { b.Queue(\"write\", \"insert into refs (from_kind, from_id) values ('message', $1), ('artifact', $1)\", id); return nil })", []string{artifactRows}, true},
		{"cast can change the source kind", "return store.RunWrite(func(b *store.Batch) error { b.Queue(\"write\", \"insert into refs (from_kind, from_id) values ('artifact-extra'::varchar(8), $1)\", id); return nil })", []string{artifactRows}, true},
		{"conflict update of its own source's row", "return store.RunWrite(func(b *store.Batch) error { b.Queue(\"write\", \"insert into refs (from_kind, from_id) values ($1, $2) on conflict (from_kind, from_id) do update set from_id = excluded.from_id\", string(message), id); return nil })", []string{artifactRows}, false},
		{"conflict update of another source's row", "return store.RunWrite(func(b *store.Batch) error { b.Queue(\"write\", \"insert into refs (from_kind, from_id) values ($1, $2) on conflict (from_id) do update set from_id = excluded.from_id\", string(message), id); return nil })", []string{artifactRows}, true},
		{"conflict update to an artifact row", "return store.RunWrite(func(b *store.Batch) error { b.Queue(\"write\", \"insert into refs (from_kind, from_id) values ($1, $2) on conflict (from_kind, from_id) do update set from_kind = 'artifact'\", string(message), id); return nil })", []string{artifactRows}, true},
		{"reassigned after capture", "r, err := plan(message, id); if err != nil { return err }; write := func() error { return r.write() }; r, err = plan(artifact, id); if err != nil { return err }; return write()", []string{artifactRows}, true},
		{"assigned in closure", "r, err := plan(message, id); if err != nil { return err }; func() { r.refs.fromKind = string(artifact) }(); return r.write()", []string{artifactRows}, true},
		{"address taken", "r, err := plan(message, id); if err != nil { return err }; retarget(&r); return r.write()", []string{artifactRows}, true},
		{"overwritten in loop", "r, err := plan(message, id); for skip { r, err = plan(artifact, id); break }; if err != nil { return err }; return r.write()", []string{artifactRows}, true},
	} {
		t.Run(control.name, func(t *testing.T) {
			problems := rowProblems(t, "func run(skip bool, given kind, id string) error { "+control.run+" }\n", control.removal...)
			if got := len(problems) != 0; got != control.problems {
				t.Errorf("cleared writer problems = %v, want finding=%t", problems, control.problems)
			}
		})
	}
	t.Run("one writer through two source kinds", func(t *testing.T) {
		problems := rowProblems(t, `func messageRoot(id string) error { r, err := plan(message, id); if err != nil { return err }; return r.write() }
func artifactRoot(id string) error { r, err := plan(artifact, id); if err != nil { return err }; return r.write() }
`, artifactRows)
		if !slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, "on the path api.artifactRoot ") }) ||
			slices.ContainsFunc(problems, func(problem string) bool { return strings.Contains(problem, "api.messageRoot") }) {
			t.Errorf("only the artifact-source root writes a row the removal clears: %v", problems)
		}
	})
	for _, control := range []struct {
		name, kind, afterCapture string
		problems                 bool
	}{
		{"returned message closure", "message", "", false},
		{"returned artifact closure", "artifact", "", true},
		{"returned unknown closure", "given", "", true},
		{"returned mixed closure", "given", "", true},
		{"returned overwritten capture", "message", "r, err = plan(artifact, id)", true},
		{"returned escaped capture", "message", "retarget(&r)", true},
	} {
		t.Run(control.name, func(t *testing.T) {
			code := `func returnedWriter(k kind, id string) (int, func() error, error) {
	r, err := plan(k, id)
	if err != nil { return 0, nil, err }
	send := func() error { return r.write() }
	` + control.afterCapture + `
	return 0, send, nil
}
func run(skip bool, given kind, id string) error {
	`
			if control.name == "returned mixed closure" {
				code += "given = message; if skip { given = artifact }; "
			}
			code += "_, send, err := returnedWriter(" + control.kind + `, id)
	if err != nil { return err }
	return send()
}`
			problems := rowProblems(t, code, artifactRows)
			if got := len(problems) != 0; got != control.problems {
				t.Errorf("returned-closure row findings = %v, want finding=%t", problems, control.problems)
			}
		})
	}
}

type clearedLockError struct {
	held, nonNil bool
}

// clearedValue keeps row-literal exclusions, struct fields and boolean implications.
// A boolean grants a lock only on outcomes whose returning paths all held it.
type clearedValue struct {
	excluded, zero bool
	fields         map[*types.Var]*clearedValue
	boolean        *clearedBoolean
}

type clearedBoolean struct {
	mayFalse, mayTrue   bool
	heldFalse, heldTrue bool
}
type clearedLockState struct {
	held, live bool
	errors     map[types.Object]clearedLockError
	values     map[types.Object]*clearedValue
}

// clearedLockKey is one invocation of fn: the lock held on entry and the values it was called
// with (contextKey), so that a call with one source kind decides nothing for another.
type clearedLockKey struct {
	fn      *lockFunction
	held    bool
	context string
}

// clearedRows is, for each cleared table, the rows each of the removal's deletes from it clears:
// those holding, in every column the delete compares, one of its literals.
type clearedRows map[string][]map[string]map[string]bool

// clearedFrame is one walk of a function's body: the values each call in it returned, and the
// join of the values its returns return.
type clearedFrame struct {
	fn       *lockFunction
	arity    int
	results  map[*ast.CallExpr][]*clearedValue
	returns  []*clearedValue
	returned bool
}
type clearedLockWalk struct {
	graph        *lockGraph
	constants    map[string]string
	tables       map[string]bool
	rows         clearedRows
	rowLiterals  map[string]bool
	named        map[string][]*lockFunction
	active       map[clearedLockKey]bool
	done         map[clearedLockKey]bool
	result       map[clearedLockKey]bool
	returns      map[clearedLockKey][]*clearedValue
	problems     []string
	stack        []string
	sentinels    map[types.Object]bool
	signatures   map[*lockFunction]*types.Signature
	literalOf    map[*lockFunction]*ast.FuncLit
	captures     map[*ast.FuncLit][]types.Object
	untracked    map[types.Object]bool
	addressed    map[types.Object][][]*types.Var
	lastAssign   map[types.Object]token.Pos
	literalRoots map[*lockFunction]bool
	constructed  map[*lockFunction]bool
}

func clearedWriterProblems(sources []sourcetest.Source, constants map[string]string, tables map[string]bool, rows clearedRows, graphs ...*lockGraph) []string {
	w := &clearedLockWalk{
		constants: constants, tables: tables, rows: rows, rowLiterals: map[string]bool{}, named: map[string][]*lockFunction{},
		active: map[clearedLockKey]bool{}, done: map[clearedLockKey]bool{}, result: map[clearedLockKey]bool{}, returns: map[clearedLockKey][]*clearedValue{},
		literalRoots: map[*lockFunction]bool{}, constructed: map[*lockFunction]bool{},
	}
	for _, predicates := range rows {
		for _, predicate := range predicates {
			for _, literals := range predicate {
				for literal := range literals {
					w.rowLiterals[literal] = true
				}
			}
		}
	}
	var functions []*lockFunction
	if len(graphs) > 0 {
		w.graph = graphs[0]
		w.sentinels = w.provenSentinels()
		w.scanFunctions()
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
	var roots []*lockFunction
	for _, fn := range functions {
		root := !called[fn]
		for _, call := range ownCalls(fn) {
			switch functionLeaf(call.Fun) {
			case "Begin", "BeginTx", "BeginFunc", "BeginTxFunc", "RetryDeadlock":
				root = true
			}
		}
		if root {
			roots = append(roots, fn)
			if w.literalOf[fn] != nil {
				w.literalRoots[fn] = true
			}
		}
	}
	for _, fn := range roots {
		if !w.literalRoots[fn] {
			w.function(fn, false, nil)
		}
	}
	for _, fn := range roots {
		if w.literalRoots[fn] && !w.constructed[fn] {
			w.function(fn, false, nil)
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
func (w *clearedLockWalk) function(fn *lockFunction, held bool, context map[types.Object]*clearedValue) (bool, []*clearedValue) {
	key := clearedLockKey{fn, held, w.contextKey(context)}
	if w.done[key] {
		return w.result[key], w.returns[key]
	}
	if w.active[key] {
		return held, nil
	}
	w.active[key] = true
	w.stack = append(w.stack, fn.name)
	frame := &clearedFrame{fn: fn, results: map[*ast.CallExpr][]*clearedValue{}}
	if signature := w.signatures[fn]; signature != nil {
		frame.arity = signature.Results().Len()
	}
	var returns []bool
	unstructured := false
	ast.Inspect(fn.body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.BranchStmt:
			unstructured = unstructured || node.Tok == token.GOTO || node.Label != nil
		case *ast.TypeSwitchStmt, *ast.SelectStmt:
			unstructured = true
		}
		return !unstructured
	})
	var out clearedLockState
	if unstructured {
		// Unknown control order proves neither a lock nor a return, but every call can still write.
		for _, call := range ownCalls(fn) {
			w.expression(frame, call, clearedLockState{live: true}, false)
		}
	} else {
		out = w.statements(frame, fn.body.List, clearedLockState{held: held, live: true, values: maps.Clone(context)}, &returns)
	}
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
	if frame.returned {
		w.returns[key] = frame.returns
	}
	return after, w.returns[key]
}
func (w *clearedLockWalk) join(a, b clearedLockState) clearedLockState {
	if !a.live {
		return b
	}
	if !b.live {
		return a
	}
	joined := clearedLockState{held: a.held && b.held, live: true}
	for object, left := range a.errors {
		if right, found := b.errors[object]; found {
			if joined.errors == nil {
				joined.errors = map[types.Object]clearedLockError{}
			}
			joined.errors[object] = clearedLockError{
				held:   (a.held || left.held || left.nonNil) && (b.held || right.held || right.nonNil),
				nonNil: left.nonNil && right.nonNil,
			}
		}
	}
	for object, left := range a.values {
		if right, found := b.values[object]; found {
			if value := w.joinValues(left, right); value != nil {
				if joined.values == nil {
					joined.values = map[types.Object]*clearedValue{}
				}
				joined.values[object] = value
			}
		}
	}
	return joined
}
func (state clearedLockState) bindError(object types.Object, value clearedLockError) clearedLockState {
	if object == nil {
		return state
	}
	state.errors = maps.Clone(state.errors)
	if state.errors == nil {
		state.errors = map[types.Object]clearedLockError{}
	}
	state.errors[object] = value
	return state
}
func (state clearedLockState) setValue(object types.Object, value *clearedValue) clearedLockState {
	if _, found := state.values[object]; value == nil && !found {
		return state
	}
	state.values = maps.Clone(state.values)
	if value == nil {
		delete(state.values, object)
		return state
	}
	if state.values == nil {
		state.values = map[types.Object]*clearedValue{}
	}
	state.values[object] = value
	return state
}

// clearedRowFilters reads, from the removal's statements, the rows each delete from a cleared
// table clears: in its WHERE's top-level conjunction, each column of the deleted relation compared
// equal to a string literal. A comparison that names a column of a USING relation, or one that
// may, restricts nothing. A delete that compares no column with a literal clears every row, and
// so does every delete of a statement that does not parse.
func clearedRowFilters(statements []string, tables map[string]bool) clearedRows {
	rows := clearedRows{}
	for _, statement := range statements {
		tree, err := sourcetest.ParseSQL(statement)
		if err != nil {
			for _, m := range projectDelete.FindAllStringSubmatch(statement, -1) {
				if tables[m[1]] {
					rows[m[1]] = append(rows[m[1]], nil)
				}
			}
			continue
		}
		sourcetest.WalkSQL(tree.ProtoReflect(), func(message protoreflect.Message) {
			deletion, ok := message.Interface().(*pg.DeleteStmt)
			if !ok || !tables[deletion.GetRelation().GetRelname()] {
				return
			}
			deleted := deletion.GetRelation().GetRelname()
			if alias := deletion.GetRelation().GetAlias().GetAliasname(); alias != "" {
				deleted = alias
			}
			joined := len(deletion.GetUsingClause()) > 0
			predicate := map[string]map[string]bool{}
			var conjuncts func(*pg.Node)
			conjuncts = func(node *pg.Node) {
				if boolean := node.GetBoolExpr(); boolean != nil && boolean.GetBoolop() == pg.BoolExprType_AND_EXPR {
					for _, argument := range boolean.GetArgs() {
						conjuncts(argument)
					}
					return
				}
				comparison := node.GetAExpr()
				if comparison == nil || comparison.GetKind() != pg.A_Expr_Kind_AEXPR_OP || len(comparison.GetName()) != 1 ||
					comparison.GetName()[0].GetString_().GetSval() != "=" {
					return
				}
				for _, sides := range [][2]*pg.Node{{comparison.GetLexpr(), comparison.GetRexpr()}, {comparison.GetRexpr(), comparison.GetLexpr()}} {
					fields, literal := sides[0].GetColumnRef().GetFields(), sides[1]
					if literal.GetAConst().GetSval() == nil {
						continue
					}
					var column string
					switch {
					case len(fields) == 1 && !joined:
						column = fields[0].GetString_().GetSval()
					case len(fields) == 2 && fields[0].GetString_().GetSval() == deleted:
						column = fields[1].GetString_().GetSval()
					}
					if column == "" {
						continue
					}
					if predicate[column] == nil {
						predicate[column] = map[string]bool{}
					}
					predicate[column][literal.GetAConst().GetSval().GetSval()] = true
				}
			}
			conjuncts(deletion.GetWhereClause())
			table := deletion.GetRelation().GetRelname()
			rows[table] = append(rows[table], predicate)
		})
	}
	return rows
}

// insertMayClear reports whether an insert into table that statement makes, call's arguments
// after the statement's at sqlIndex bound to its parameters, can write a row a delete of the
// removal clears: a row keeps out of a delete when one column the delete compares holds a value
// of none of its literals. An ON CONFLICT DO UPDATE writes the existing row that conflicts, so
// there only a column of the conflict target the update leaves unassigned keeps that row out.
func (w *clearedLockWalk) insertMayClear(frame *clearedFrame, state clearedLockState, call *ast.CallExpr, sqlIndex int, statement, table string) bool {
	predicates, filtered := w.rows[table]
	if !filtered {
		return true
	}
	tree, err := sourcetest.ParseSQL(statement)
	if err != nil {
		return true
	}
	may, found := false, false
	sourcetest.WalkSQL(tree.ProtoReflect(), func(message protoreflect.Message) {
		insert, ok := message.Interface().(*pg.InsertStmt)
		if !ok || insert.GetRelation().GetRelname() != table {
			return
		}
		found = true
		var columns []string
		for _, column := range insert.GetCols() {
			columns = append(columns, column.GetResTarget().GetName())
		}
		var conflict, assigned []string
		upsert := insert.GetOnConflictClause().GetAction() == pg.OnConflictAction_ONCONFLICT_UPDATE
		if upsert {
			for _, element := range insert.GetOnConflictClause().GetInfer().GetIndexElems() {
				conflict = append(conflict, element.GetIndexElem().GetName())
			}
			for _, target := range insert.GetOnConflictClause().GetTargetList() {
				assigned = append(assigned, target.GetResTarget().GetName())
			}
		}
		query := insert.GetSelectStmt().GetSelectStmt()
		if query == nil || query.GetOp() != pg.SetOperation_SETOP_NONE {
			may = true
			return
		}
		var rows [][]*pg.Node
		for _, list := range query.GetValuesLists() {
			rows = append(rows, list.GetList().GetItems())
		}
		if len(rows) == 0 {
			var row []*pg.Node
			for _, target := range query.GetTargetList() {
				row = append(row, target.GetResTarget().GetVal())
			}
			rows = append(rows, row)
		}
		for _, row := range rows {
			for _, predicate := range predicates {
				cleared := true
				for column, literals := range predicate {
					index := slices.Index(columns, column)
					if index < 0 || index >= len(row) || w.columnMay(frame, state, call, sqlIndex, row[index], literals) ||
						upsert && (!slices.Contains(conflict, column) || slices.Contains(assigned, column)) {
						continue
					}
					cleared = false
				}
				may = may || cleared
			}
		}
	})
	return may || !found
}
func (w *clearedLockWalk) columnMay(frame *clearedFrame, state clearedLockState, call *ast.CallExpr, sqlIndex int, node *pg.Node, literals map[string]bool) bool {
	if literal := node.GetAConst(); literal.GetSval() != nil {
		return literals[literal.GetSval().GetSval()]
	}
	parameter := node.GetParamRef()
	if parameter == nil {
		return true
	}
	index := sqlIndex + int(parameter.GetNumber())
	if index >= len(call.Args) || call.Ellipsis.IsValid() && index >= len(call.Args)-1 {
		return true
	}
	value := w.value(frame, state, call.Args[index])
	return value == nil || !value.excluded
}

// scanFunctions records what binds the values of each function: its signature, the literal a
// function literal is, and, for each local variable, the last assignment that names it, the
// parts of it whose address is taken, and whether a function literal that captures it assigns it.
func (w *clearedLockWalk) scanFunctions() {
	w.signatures = map[*lockFunction]*types.Signature{}
	w.literalOf = map[*lockFunction]*ast.FuncLit{}
	w.captures = map[*ast.FuncLit][]types.Object{}
	w.untracked = map[types.Object]bool{}
	w.addressed = map[types.Object][][]*types.Var{}
	w.lastAssign = map[types.Object]token.Pos{}
	info := w.graph.info
	for object, fn := range w.graph.declared {
		w.signatures[fn], _ = object.Type().(*types.Signature)
	}
	for literal, fn := range w.graph.literals {
		w.literalOf[fn] = literal
		w.signatures[fn], _ = info.TypeOf(literal).(*types.Signature)
	}
	for _, source := range w.graph.sources {
		var stack []ast.Node
		var literals []*ast.FuncLit
		ast.Inspect(source.File, func(node ast.Node) bool {
			if node == nil {
				if _, ok := stack[len(stack)-1].(*ast.FuncLit); ok {
					literals = literals[:len(literals)-1]
				}
				stack = stack[:len(stack)-1]
				return true
			}
			stack = append(stack, node)
			var targets []ast.Expr
			switch n := node.(type) {
			case *ast.FuncLit:
				literals = append(literals, n)
			case *ast.AssignStmt:
				for _, target := range n.Lhs {
					if id, ok := target.(*ast.Ident); !ok || n.Tok != token.DEFINE || info.Defs[id] == nil {
						targets = append(targets, target)
					}
				}
			case *ast.IncDecStmt:
				targets = []ast.Expr{n.X}
			case *ast.RangeStmt:
				if n.Tok == token.ASSIGN {
					targets = []ast.Expr{n.Key, n.Value}
				}
			case *ast.UnaryExpr:
				if n.Op == token.AND {
					w.addressOf(n.X)
				}
			case *ast.SelectorExpr:
				// A method of a pointer receiver called on an addressable value takes its address.
				if selection := info.Selections[n]; selection != nil && selection.Kind() == types.MethodVal {
					_, pointerReceiver := selection.Obj().Type().(*types.Signature).Recv().Type().(*types.Pointer)
					if receiver := info.TypeOf(n.X); pointerReceiver && receiver != nil {
						if _, pointer := receiver.Underlying().(*types.Pointer); !pointer {
							w.addressOf(n.X)
						}
					}
				}
			}
			for _, target := range targets {
				root, _, _ := w.place(target)
				if root == nil {
					continue
				}
				w.lastAssign[root] = max(w.lastAssign[root], node.Pos())
				if len(literals) > 0 {
					if inner := literals[len(literals)-1]; root.Pos() < inner.Pos() || root.Pos() >= inner.End() {
						w.untracked[root] = true
					}
				}
			}
			return true
		})
	}
}
func (w *clearedLockWalk) addressOf(expr ast.Expr) {
	if root, path, _ := w.place(expr); root != nil {
		w.addressed[root] = append(w.addressed[root], path)
	}
}

// captured is every local variable of an enclosing function that literal names.
func (w *clearedLockWalk) captured(literal *ast.FuncLit) []types.Object {
	if objects, found := w.captures[literal]; found {
		return objects
	}
	objects := []types.Object{}
	ast.Inspect(literal.Body, func(node ast.Node) bool {
		if id, ok := node.(*ast.Ident); ok {
			if object := w.graph.info.Uses[id]; clearedLocal(object) && (object.Pos() < literal.Pos() || object.Pos() >= literal.End()) && !slices.Contains(objects, object) {
				objects = append(objects, object)
			}
		}
		return true
	})
	w.captures[literal] = objects
	return objects
}
func clearedLocal(object types.Object) bool {
	variable, ok := object.(*types.Var)
	return ok && !variable.IsField() && variable.Pkg() != nil && variable.Parent() != nil && variable.Parent() != variable.Pkg().Scope()
}
func clearedString(t types.Type) bool {
	if t == nil {
		return false
	}
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}
func clearedBooleanType(t types.Type) bool {
	if t == nil {
		return false
	}
	basic, ok := t.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsBoolean != 0
}
func clearedTracked(t types.Type) bool {
	if t == nil {
		return false
	}
	_, structure := t.Underlying().(*types.Struct)
	return structure || clearedString(t) || clearedBooleanType(t)
}
func clearedFieldPath(t types.Type, index []int) []*types.Var {
	path := make([]*types.Var, 0, len(index))
	for _, position := range index {
		if t == nil {
			return nil
		}
		structure, ok := t.Underlying().(*types.Struct)
		if !ok || position >= structure.NumFields() {
			return nil
		}
		field := structure.Field(position)
		path = append(path, field.Origin())
		t = field.Type()
	}
	return path
}
func (w *clearedLockWalk) text(literal string) *clearedValue {
	if w.rowLiterals[literal] {
		return nil
	}
	return &clearedValue{excluded: true}
}
func (w *clearedLockWalk) zeroValue(t types.Type) *clearedValue {
	switch {
	case clearedString(t):
		return w.text("")
	case clearedBooleanType(t):
		return &clearedValue{boolean: &clearedBoolean{mayFalse: true}}
	case clearedTracked(t):
		return &clearedValue{zero: true}
	}
	return nil
}
func (w *clearedLockWalk) field(value *clearedValue, field *types.Var) *clearedValue {
	if value == nil || value.excluded {
		return nil
	}
	if known, found := value.fields[field]; found {
		return known
	}
	if value.zero {
		return w.zeroValue(field.Type())
	}
	return nil
}
func (w *clearedLockWalk) withField(value *clearedValue, path []*types.Var, field *clearedValue) *clearedValue {
	if len(path) == 0 {
		return field
	}
	next := &clearedValue{fields: map[*types.Var]*clearedValue{}}
	if value != nil && !value.excluded {
		next.zero = value.zero
		maps.Copy(next.fields, value.fields)
	}
	next.fields[path[0]] = w.withField(w.field(value, path[0]), path[1:], field)
	return next
}
func (w *clearedLockWalk) joinValues(a, b *clearedValue) *clearedValue {
	if a == nil || b == nil {
		return nil
	}
	if a.boolean != nil || b.boolean != nil {
		if a.boolean == nil || b.boolean == nil {
			return nil
		}
		left, right := a.boolean, b.boolean
		return &clearedValue{boolean: &clearedBoolean{
			mayFalse:  left.mayFalse || right.mayFalse,
			mayTrue:   left.mayTrue || right.mayTrue,
			heldFalse: (!left.mayFalse || left.heldFalse) && (!right.mayFalse || right.heldFalse),
			heldTrue:  (!left.mayTrue || left.heldTrue) && (!right.mayTrue || right.heldTrue),
		}}
	}
	if a.excluded || b.excluded {
		if a.excluded && b.excluded {
			return a
		}
		return nil
	}
	joined := &clearedValue{zero: a.zero && b.zero, fields: map[*types.Var]*clearedValue{}}
	for _, fields := range []map[*types.Var]*clearedValue{a.fields, b.fields} {
		for field := range fields {
			if _, done := joined.fields[field]; done {
				continue
			}
			if value := w.joinValues(w.field(a, field), w.field(b, field)); value != nil || joined.zero {
				joined.fields[field] = value
			}
		}
	}
	if !joined.zero && len(joined.fields) == 0 {
		return nil
	}
	return joined
}
func (w *clearedLockWalk) joinResults(a, b []*clearedValue) []*clearedValue {
	if len(a) != len(b) {
		return nil
	}
	joined := make([]*clearedValue, len(a))
	for index := range a {
		joined[index] = w.joinValues(a[index], b[index])
	}
	return joined
}
func (w *clearedLockWalk) contextKey(context map[types.Object]*clearedValue) string {
	parts := make([]string, 0, len(context))
	for object, value := range context {
		parts = append(parts, fmt.Sprintf("%d %s", object.Pos(), w.valueKey(value)))
	}
	slices.Sort(parts)
	return strings.Join(parts, ";")
}
func (w *clearedLockWalk) valueKey(value *clearedValue) string {
	switch {
	case value == nil:
		return "?"
	case value.excluded:
		return "x"
	case value.boolean != nil:
		b := value.boolean
		return fmt.Sprintf("b%t%t/%t%t", b.mayFalse, b.mayTrue, b.heldFalse, b.heldTrue)
	}
	var parts []string
	for field, known := range value.fields {
		if key := w.valueKey(known); value.zero && key != w.valueKey(w.zeroValue(field.Type())) || !value.zero && known != nil {
			parts = append(parts, fmt.Sprintf("%d=%s", field.Pos(), key))
		}
	}
	slices.Sort(parts)
	if value.zero {
		return "{0 " + strings.Join(parts, " ") + "}"
	}
	return "{" + strings.Join(parts, " ") + "}"
}

// local is a local variable's value in state, its address-taken parts unknown; a variable a
// capturing literal assigns is unknown throughout.
func (w *clearedLockWalk) local(state clearedLockState, object types.Object) *clearedValue {
	value, found := state.values[object]
	if !found || w.untracked[object] {
		return nil
	}
	for _, path := range w.addressed[object] {
		if value = w.withField(value, path, nil); value == nil {
			return nil
		}
	}
	return value
}
func (w *clearedLockWalk) value(frame *clearedFrame, state clearedLockState, expr ast.Expr) *clearedValue {
	if w.graph == nil {
		return nil
	}
	expr = ast.Unparen(expr)
	if typed, found := w.graph.info.Types[expr]; found && typed.Value != nil {
		if typed.Value.Kind() == constant.String {
			return w.text(constant.StringVal(typed.Value))
		}
		if typed.Value.Kind() == constant.Bool {
			truth := constant.BoolVal(typed.Value)
			return &clearedValue{boolean: &clearedBoolean{mayFalse: !truth, mayTrue: truth}}
		}
		return nil
	}
	switch e := expr.(type) {
	case *ast.Ident:
		return w.local(state, w.graph.info.Uses[e])
	case *ast.SelectorExpr:
		selection := w.graph.info.Selections[e]
		if selection == nil || selection.Kind() != types.FieldVal || selection.Indirect() {
			return nil
		}
		path := clearedFieldPath(w.graph.info.TypeOf(e.X), selection.Index())
		if path == nil {
			return nil
		}
		value := w.value(frame, state, e.X)
		for _, field := range path {
			value = w.field(value, field)
		}
		return value
	case *ast.CompositeLit:
		literalType := w.graph.info.TypeOf(e)
		if literalType == nil {
			return nil
		}
		structure, ok := literalType.Underlying().(*types.Struct)
		if !ok {
			return nil
		}
		value := &clearedValue{zero: true, fields: map[*types.Var]*clearedValue{}}
		for index, element := range e.Elts {
			var field *types.Var
			if pair, keyed := element.(*ast.KeyValueExpr); keyed {
				if key, named := pair.Key.(*ast.Ident); named {
					field, _ = w.graph.info.Uses[key].(*types.Var)
				}
				element = pair.Value
			} else if index < structure.NumFields() {
				field = structure.Field(index)
			}
			if field == nil {
				return nil
			}
			value.fields[field.Origin()] = w.value(frame, state, element)
		}
		return value
	case *ast.CallExpr:
		if typed := w.graph.info.Types[e.Fun]; typed.IsType() {
			if len(e.Args) == 1 && clearedString(typed.Type) && clearedString(w.graph.info.TypeOf(e.Args[0])) {
				return w.value(frame, state, e.Args[0])
			}
			return nil
		}
		if results := frame.results[e]; len(results) == 1 {
			return results[0]
		}
	}
	return nil
}

// place is the local variable an assignment to expr writes and the fields of it the write
// names; exact is false where the write reaches through an index, so it leaves those fields
// unknown.
func (w *clearedLockWalk) place(expr ast.Expr) (types.Object, []*types.Var, bool) {
	switch e := ast.Unparen(expr).(type) {
	case *ast.Ident:
		if object := w.graph.info.ObjectOf(e); clearedLocal(object) {
			return object, nil, true
		}
	case *ast.SelectorExpr:
		selection := w.graph.info.Selections[e]
		if selection == nil || selection.Kind() != types.FieldVal || selection.Indirect() {
			return nil, nil, false
		}
		root, path, exact := w.place(e.X)
		fields := clearedFieldPath(w.graph.info.TypeOf(e.X), selection.Index())
		if root == nil || fields == nil {
			return root, path, false
		}
		return root, append(slices.Clone(path), fields...), exact
	case *ast.IndexExpr:
		root, path, _ := w.place(e.X)
		return root, path, false
	}
	return nil, nil, false
}
func (w *clearedLockWalk) assign(state clearedLockState, target ast.Expr, value *clearedValue) clearedLockState {
	if w.graph == nil {
		return state
	}
	root, path, exact := w.place(target)
	if root == nil || w.untracked[root] || !clearedTracked(root.Type()) {
		return state
	}
	if !exact {
		value = nil
	}
	targetType := root.Type()
	if len(path) > 0 {
		targetType = path[len(path)-1].Type()
	}
	value = clearedWithBooleanLock(value, targetType, state.held)
	return state.setValue(root, w.withField(state.values[root], path, value))
}

func clearedWithBooleanLock(value *clearedValue, t types.Type, held bool) *clearedValue {
	if !held || !clearedBooleanType(t) {
		return value
	}
	fact := clearedBoolean{mayFalse: true, mayTrue: true}
	if value != nil && value.boolean != nil {
		fact = *value.boolean
	}
	fact.heldFalse, fact.heldTrue = true, true
	return &clearedValue{boolean: &fact}
}

// A new transaction keeps value provenance, not a previous transaction's conditional lock.
func clearedWithoutBooleanLocks(value *clearedValue) *clearedValue {
	if value == nil {
		return nil
	}
	copy := *value
	changed := false
	fieldsCopied := false
	if fact := value.boolean; fact != nil && (fact.heldFalse || fact.heldTrue) {
		copy.boolean = &clearedBoolean{mayFalse: fact.mayFalse, mayTrue: fact.mayTrue}
		changed = true
	}
	for field, known := range value.fields {
		if cleared := clearedWithoutBooleanLocks(known); cleared != known {
			if !fieldsCopied {
				copy.fields = maps.Clone(value.fields)
				fieldsCopied = true
			}
			copy.fields[field] = cleared
			changed = true
		}
	}
	if changed {
		return &copy
	}
	return value
}

// invalidate leaves unknown every local variable node assigns: a loop's body before its first
// pass, so that the one pass the walk makes stands for all, and a statement the walk does not
// read in order.
func (w *clearedLockWalk) invalidate(state clearedLockState, node ast.Node) clearedLockState {
	if w.graph == nil || node == nil || len(state.values) == 0 {
		return state
	}
	ast.Inspect(node, func(node ast.Node) bool {
		var targets []ast.Expr
		switch n := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.AssignStmt:
			targets = n.Lhs
		case *ast.IncDecStmt:
			targets = []ast.Expr{n.X}
		case *ast.RangeStmt:
			targets = []ast.Expr{n.Key, n.Value}
		}
		for _, target := range targets {
			if root, _, _ := w.place(target); root != nil {
				state = state.setValue(root, nil)
			}
		}
		return true
	})
	return state
}

// invocation is the context callee runs in from call: the values of the variables it captures,
// which no assignment after the literal changes, and, where call runs callee itself rather than
// passing it, its receiver and parameters.
func (w *clearedLockWalk) invocation(frame *clearedFrame, state clearedLockState, call *ast.CallExpr, callee *lockFunction, direct bool) map[types.Object]*clearedValue {
	if w.graph == nil {
		return nil
	}
	context := map[types.Object]*clearedValue{}
	bind := func(object types.Object, value *clearedValue) {
		if object != nil && value != nil && clearedTracked(object.Type()) {
			context[object] = value
		}
	}
	if literal := w.literalOf[callee]; literal != nil {
		for _, object := range w.captured(literal) {
			if w.lastAssign[object] < literal.Pos() {
				bind(object, w.local(state, object))
			}
		}
	}
	signature := w.signatures[callee]
	if !direct || signature == nil {
		return context
	}
	if selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr); ok && signature.Recv() != nil {
		selection := w.graph.info.Selections[selector]
		receiver := w.graph.info.TypeOf(selector.X)
		_, pointer := signature.Recv().Type().(*types.Pointer)
		if selection != nil && selection.Kind() == types.MethodVal && !selection.Indirect() && !pointer && receiver != nil && !types.IsInterface(receiver) {
			bind(signature.Recv(), w.value(frame, state, selector.X))
		}
	}
	var values []*clearedValue
	if len(call.Args) == 1 {
		if inner, ok := ast.Unparen(call.Args[0]).(*ast.CallExpr); ok && len(frame.results[inner]) > 1 {
			values = frame.results[inner]
		}
	}
	if values == nil {
		for _, argument := range call.Args {
			values = append(values, w.value(frame, state, argument))
		}
	}
	params := signature.Params()
	for index := 0; index < params.Len() && index < len(values); index++ {
		if signature.Variadic() && index == params.Len()-1 {
			break
		}
		bind(params.At(index), values[index])
	}
	return context
}
func (w *clearedLockWalk) returned(frame *clearedFrame, state clearedLockState, results []ast.Expr) {
	values := make([]*clearedValue, frame.arity)
	if len(results) == 0 {
		if signature := w.signatures[frame.fn]; signature != nil {
			for index := range values {
				values[index] = w.local(state, signature.Results().At(index))
			}
		}
	}
	if len(results) == 1 && frame.arity > 1 {
		if call, ok := ast.Unparen(results[0]).(*ast.CallExpr); ok && len(frame.results[call]) == frame.arity {
			copy(values, frame.results[call])
		}
	} else if len(results) == frame.arity {
		for index, result := range results {
			values[index] = w.value(frame, state, result)
		}
	}
	// A deferred function that assigns a named result, or one reached through its address,
	// changes what the function returns after its return statement.
	if signature := w.signatures[frame.fn]; signature != nil {
		for index := range values {
			result := signature.Results().At(index)
			values[index] = clearedWithBooleanLock(values[index], result.Type(), state.held)
			if w.untracked[result] || len(w.addressed[result]) > 0 {
				values[index] = nil
			}
		}
	}
	if !frame.returned {
		frame.returns, frame.returned = values, true
		return
	}
	for index := range frame.returns {
		frame.returns[index] = w.joinValues(frame.returns[index], values[index])
	}
}
func (w *clearedLockWalk) errorObject(value ast.Expr) types.Object {
	if w.graph == nil {
		return nil
	}
	var object types.Object
	switch value := ast.Unparen(value).(type) {
	case *ast.Ident:
		if value.Name != "_" {
			object = w.graph.info.ObjectOf(value)
		}
	case *ast.SelectorExpr:
		if w.graph.info.Selections[value] == nil {
			object = w.graph.info.ObjectOf(value.Sel)
		}
	}
	if object != nil && types.Identical(object.Type(), types.Universe.Lookup("error").Type()) {
		return object
	}
	return nil
}
func (w *clearedLockWalk) callReturnsError(call *ast.CallExpr) bool {
	if w.graph == nil {
		return false
	}
	result := w.graph.info.TypeOf(call)
	if tuple, ok := result.(*types.Tuple); ok {
		if tuple.Len() == 0 {
			return false
		}
		result = tuple.At(tuple.Len() - 1).Type()
	}
	return result != nil && types.Identical(result, types.Universe.Lookup("error").Type())
}
func (w *clearedLockWalk) nonNilError(call *ast.CallExpr) bool {
	if w.graph == nil {
		return false
	}
	var object types.Object
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		object = w.graph.info.Uses[fun]
	case *ast.SelectorExpr:
		object = w.graph.info.Uses[fun.Sel]
	}
	constructor, ok := object.(*types.Func)
	if !ok || constructor.Pkg() == nil || constructor.Signature().Recv() != nil {
		return false
	}
	path := constructor.Pkg().Path()
	return path == "errors" && constructor.Name() == "New" || path == "fmt" && constructor.Name() == "Errorf"
}

// provenSentinels is every package-level variable the graph's sources initialise with a non-nil
// constructor call and never assign, range into or take the address of again, so its value is
// always that error.
func (w *clearedLockWalk) provenSentinels() map[types.Object]bool {
	sentinels := map[types.Object]bool{}
	for _, source := range w.graph.sources {
		for _, declared := range source.File.Decls {
			declaration, ok := declared.(*ast.GenDecl)
			if !ok || declaration.Tok != token.VAR {
				continue
			}
			for _, spec := range declaration.Specs {
				value := spec.(*ast.ValueSpec)
				if len(value.Values) != len(value.Names) {
					continue
				}
				for index, name := range value.Names {
					call, ok := ast.Unparen(value.Values[index]).(*ast.CallExpr)
					if object := w.graph.info.Defs[name]; ok && object != nil && w.nonNilError(call) {
						sentinels[object] = true
					}
				}
			}
		}
	}
	for _, source := range w.graph.sources {
		ast.Inspect(source.File, func(node ast.Node) bool {
			var targets []ast.Expr
			switch n := node.(type) {
			case *ast.AssignStmt:
				targets = n.Lhs
			case *ast.RangeStmt:
				if n.Tok == token.ASSIGN {
					targets = []ast.Expr{n.Key, n.Value}
				}
			case *ast.UnaryExpr:
				if n.Op == token.AND {
					targets = []ast.Expr{n.X}
				}
			}
			for _, target := range targets {
				switch t := ast.Unparen(target).(type) {
				case *ast.Ident:
					delete(sentinels, w.graph.info.Uses[t])
				case *ast.SelectorExpr:
					delete(sentinels, w.graph.info.Uses[t.Sel])
				}
			}
			return true
		})
	}
	return sentinels
}
func (w *clearedLockWalk) errorValue(bound map[types.Object]clearedLockError, value ast.Expr) clearedLockError {
	object := w.errorObject(value)
	result := bound[object]
	result.nonNil = result.nonNil || w.sentinels[object]
	return result
}
func (w *clearedLockWalk) condition(frame *clearedFrame, state clearedLockState, condition ast.Expr, truth bool) clearedLockState {
	if !state.live {
		return state
	}
	if value := w.value(frame, state, condition); value != nil && value.boolean != nil {
		fact := *value.boolean
		if truth {
			state.live = fact.mayTrue
			state.held = state.held || fact.heldTrue
			fact.mayFalse = false
		} else {
			state.live = fact.mayFalse
			state.held = state.held || fact.heldFalse
			fact.mayTrue = false
		}
		return w.assign(state, condition, &clearedValue{boolean: &fact})
	}
	switch expr := ast.Unparen(condition).(type) {
	case *ast.UnaryExpr:
		if expr.Op == token.NOT {
			return w.condition(frame, state, expr.X, !truth)
		}
	case *ast.BinaryExpr:
		if expr.Op == token.LAND && truth || expr.Op == token.LOR && !truth {
			return w.condition(frame, w.condition(frame, state, expr.X, truth), expr.Y, truth)
		}
		if expr.Op != token.EQL && expr.Op != token.NEQ {
			return state
		}
		if w.graph != nil {
			for _, sides := range [][2]ast.Expr{{expr.X, expr.Y}, {expr.Y, expr.X}} {
				if typed := w.graph.info.Types[ast.Unparen(sides[1])]; typed.Value != nil && typed.Value.Kind() == constant.Bool {
					wanted := constant.BoolVal(typed.Value)
					if expr.Op == token.NEQ {
						wanted = !wanted
					}
					return w.condition(frame, state, sides[0], truth == wanted)
				}
			}
		}
		value, other := expr.X, expr.Y
		if id, ok := ast.Unparen(value).(*ast.Ident); ok && id.Name == "nil" {
			value, other = other, value
		}
		nilValue, ok := ast.Unparen(other).(*ast.Ident)
		object := w.errorObject(value)
		if !ok || nilValue.Name != "nil" || object == nil {
			return state
		}
		bound := state.errors[object]
		bound.nonNil = truth == (expr.Op == token.NEQ)
		if !bound.nonNil {
			state.held = state.held || bound.held
		}
		return state.bindError(object, bound)
	}
	return state
}
func (w *clearedLockWalk) statements(frame *clearedFrame, list []ast.Stmt, state clearedLockState, returns *[]bool) clearedLockState {
	for _, statement := range list {
		if !state.live {
			break
		}
		state = w.statement(frame, statement, state, returns)
	}
	return state
}
func (w *clearedLockWalk) statement(frame *clearedFrame, node ast.Stmt, state clearedLockState, returns *[]bool) clearedLockState {
	switch s := node.(type) {
	case *ast.AssignStmt:
		prior := state.errors
		values := make([]*clearedValue, len(s.Lhs))
		for index, value := range s.Rhs {
			var onNil bool
			state, onNil = w.expression(frame, value, state, false)
			if state.errors == nil {
				prior = nil
			}
			target := index
			call, returnsError := ast.Unparen(value).(*ast.CallExpr)
			returnsError = returnsError && w.callReturnsError(call)
			if len(s.Rhs) == 1 {
				target = len(s.Lhs) - 1
				for _, other := range s.Lhs[:target] {
					state = state.bindError(w.errorObject(other), clearedLockError{})
				}
				if results := frame.results[call]; len(s.Lhs) > 1 && len(results) == len(s.Lhs) {
					copy(values, results)
				}
			}
			if len(s.Rhs) == len(s.Lhs) && (s.Tok == token.ASSIGN || s.Tok == token.DEFINE) {
				values[index] = w.value(frame, state, value)
			}
			if target >= len(s.Lhs) {
				continue
			}
			bound := w.errorValue(prior, value)
			if returnsError {
				bound = clearedLockError{held: onNil}
				bound.nonNil = w.nonNilError(call)
			}
			state = state.bindError(w.errorObject(s.Lhs[target]), bound)
		}
		for index, target := range s.Lhs {
			state = w.assign(state, target, values[index])
		}
	case *ast.DeclStmt:
		for _, spec := range s.Decl.(*ast.GenDecl).Specs {
			declaration, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for _, name := range declaration.Names {
				state = state.bindError(w.errorObject(name), clearedLockError{})
			}
			values := make([]*clearedValue, len(declaration.Names))
			for index, name := range declaration.Names {
				if w.graph != nil && len(declaration.Values) == 0 {
					if object := w.graph.info.Defs[name]; object != nil {
						values[index] = w.zeroValue(object.Type())
					}
				}
			}
			for index, value := range declaration.Values {
				var onNil bool
				state, onNil = w.expression(frame, value, state, false)
				target := index
				if len(declaration.Values) == 1 {
					target = len(declaration.Names) - 1
					if call, ok := ast.Unparen(value).(*ast.CallExpr); ok && len(declaration.Names) > 1 && len(frame.results[call]) == len(declaration.Names) {
						copy(values, frame.results[call])
					}
				}
				if len(declaration.Values) == len(declaration.Names) {
					values[index] = w.value(frame, state, value)
				}
				bound := w.errorValue(state.errors, value)
				if call, ok := ast.Unparen(value).(*ast.CallExpr); ok && w.callReturnsError(call) {
					bound = clearedLockError{held: onNil}
					bound.nonNil = w.nonNilError(call)
				}
				state = state.bindError(w.errorObject(declaration.Names[target]), bound)
			}
			for index, name := range declaration.Names {
				state = w.assign(state, name, values[index])
			}
		}
	case *ast.ReturnStmt:
		onNil := state.held
		for _, value := range s.Results {
			state, onNil = w.expression(frame, value, state, false)
		}
		w.returned(frame, state, s.Results)
		success := len(s.Results) == 0
		if len(s.Results) > 0 {
			last := ast.Unparen(s.Results[len(s.Results)-1])
			if id, ok := last.(*ast.Ident); ok && id.Name == "nil" {
				success = true
			} else if object := w.errorObject(last); object != nil {
				bound := w.errorValue(state.errors, last)
				success = !bound.nonNil
				state.held = state.held || bound.held
			} else if w.graph != nil && types.Identical(w.graph.info.TypeOf(last), types.Universe.Lookup("error").Type()) {
				success = true
			}
			if call, ok := last.(*ast.CallExpr); ok {
				success = !w.nonNilError(call)
				if success {
					state.held = onNil
				}
			}
		}
		if signature := w.signatures[frame.fn]; signature != nil && signature.Results().Len() > 0 &&
			clearedBooleanType(signature.Results().At(signature.Results().Len()-1).Type()) {
			// Boolean success is conditional even for a forwarded or naked return.
			success = false
		}
		if success {
			*returns = append(*returns, state.held)
		}
		state.live = false
	case *ast.BlockStmt:
		return w.statements(frame, s.List, state, returns)
	case *ast.IfStmt:
		if s.Init != nil {
			state = w.statement(frame, s.Init, state, returns)
		}
		state, _ = w.expression(frame, s.Cond, state, false)
		yes := w.statements(frame, s.Body.List, w.condition(frame, state, s.Cond, true), returns)
		no := w.condition(frame, state, s.Cond, false)
		if s.Else != nil {
			no = w.statement(frame, s.Else, no, returns)
		}
		return w.join(yes, no)
	case *ast.RangeStmt:
		state, _ = w.expression(frame, s.X, state, false)
		state = w.invalidate(state, s)
		bodyState := state.bindError(w.errorObject(s.Key), clearedLockError{})
		bodyState = bodyState.bindError(w.errorObject(s.Value), clearedLockError{})
		body := w.statements(frame, s.Body.List, bodyState, returns)
		state.errors = w.join(state, body).errors
	case *ast.ForStmt:
		if s.Init != nil {
			state = w.statement(frame, s.Init, state, returns)
		}
		state = w.invalidate(state, s.Body)
		state = w.invalidate(state, s.Post)
		state, _ = w.expression(frame, s.Cond, state, false)
		body := w.statements(frame, s.Body.List, state, returns)
		if s.Post != nil && body.live {
			body = w.statement(frame, s.Post, body, returns)
		}
		state.errors = w.join(state, body).errors
	case *ast.SwitchStmt:
		if s.Init != nil {
			state = w.statement(frame, s.Init, state, returns)
		}
		state, _ = w.expression(frame, s.Tag, state, false)
		for _, item := range s.Body.List {
			if body := item.(*ast.CaseClause).Body; len(body) > 0 {
				// A clause reached by fallthrough starts from what the clause before it assigned.
				if branch, ok := body[len(body)-1].(*ast.BranchStmt); ok && branch.Tok == token.FALLTHROUGH {
					state = w.invalidate(state, s.Body)
					break
				}
			}
		}
		var joined clearedLockState
		exhaustive := false
		remaining := state
		for _, item := range s.Body.List {
			clause := item.(*ast.CaseClause)
			branch := remaining
			if clause.List == nil {
				exhaustive = true
				if s.Tag == nil {
					for _, other := range s.Body.List {
						for _, condition := range other.(*ast.CaseClause).List {
							branch = w.condition(frame, branch, condition, false)
						}
					}
				}
			} else if s.Tag == nil {
				if len(clause.List) == 1 {
					branch = w.condition(frame, branch, clause.List[0], true)
				}
				for _, condition := range clause.List {
					remaining = w.condition(frame, remaining, condition, false)
				}
			}
			joined = w.join(joined, w.statements(frame, clause.Body, branch, returns))
		}
		if !exhaustive {
			joined = w.join(joined, remaining)
		}
		return joined
	case *ast.DeferStmt:
		state, _ = w.expression(frame, s.Call, state, true)
	case *ast.GoStmt:
		state, _ = w.expression(frame, s.Call, state, true)
	default:
		state, _ = w.expression(frame, node, state, false)
		state = w.invalidate(state, node)
	}
	return state
}
func (w *clearedLockWalk) expression(frame *clearedFrame, node ast.Node, state clearedLockState, delayed bool) (clearedLockState, bool) {
	if node == nil {
		return state, state.held
	}
	fn := frame.fn
	var rootCall *ast.CallExpr
	if expr, ok := node.(ast.Expr); ok {
		rootCall, _ = ast.Unparen(expr).(*ast.CallExpr)
	}
	onNil := state.held
	ast.Inspect(node, func(n ast.Node) bool {
		if literal, ok := n.(*ast.FuncLit); ok {
			if w.graph != nil {
				callee := w.graph.literals[literal]
				if w.literalRoots[callee] {
					w.constructed[callee] = true
					// Construction supplies captures, not a held lock or an execution.
					w.function(callee, false, w.invocation(frame, state, nil, callee, false))
				}
			}
			return false
		}
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		state, _ = w.expression(frame, call.Fun, state, false)
		for _, arg := range call.Args {
			state, _ = w.expression(frame, arg, state, false)
		}
		name := functionLeaf(call.Fun)
		if w.graph != nil {
			if resolved := calledFunctionName(w.graph, call); resolved != "" {
				name = resolved
			}
		}
		before := state
		later := delayed && call == rootCall
		if later {
			// Only the operands run now; the invocation has no proved share of this transaction's lock.
			state = clearedLockState{live: true, values: state.values}
		}
		locked := false
		switch name {
		// lockedOwnerRead returns the reader an owner check calls at once, which takes the owner's
		// lock before its read (store.LockOwnerAndRead, api/owner.go): the lock is held from the
		// check on, though the graph cannot follow a call through the returned function value.
		// joinLiveWrite takes the document owner's lock (lockArtifactOwner) before the writer slot,
		// or returns the write this transaction already joined, which took it (docs/livewrite.go:269).
		// lockArtifactOwner's fast return reads heldOwner from this transaction's ledger;
		// holdOwner is recorded only after LockOwnerAndRead succeeds in that transaction.
		// The graph does not resolve a call through the docs.API interface: its ReplaceText takes the
		// live document's owner lock through applyLive (docs.Service.ReplaceText); its SeedText
		// writes a document the calling transaction created, which no other transaction, the
		// removal's included, can read before it commits (docs.WriteDocumentText's created).
		case "store.LockOwner", "store.LockOwners", "store.LockOwnersShared", "store.TryLockOwners", "store.LockOwnerAndRead", "api.lockedOwnerRead", "docs.Service.joinLiveWrite", "docs.lockArtifactOwner", "docs.API.ReplaceText", "docs.API.SeedText", "docs.LockDocumentRoom", "docs.lockDocumentRoom", "store.lockDocumentSearchRooms":
			locked = true
		}
		leaf := functionLeaf(call.Fun)
		transaction := leaf == "Begin" || leaf == "BeginTx" || leaf == "BeginFunc" || leaf == "BeginTxFunc" || leaf == "RetryDeadlock"
		if transaction {
			state.held = false
			state.errors = nil
			for object, value := range state.values {
				if cleared := clearedWithoutBooleanLocks(value); cleared != value {
					state = state.setValue(object, cleared)
				}
			}
		}
		entry := state.held
		if locked {
			state.held = true
		} else {
			for index, arg := range call.Args {
				statement, known := sourcetest.LiteralText(arg, fn.pkg, w.constants)
				if !known {
					continue
				}
				writes, err := sourcetest.MutationTargets(statement)
				if err != nil {
					if sourcetest.SQLStart.MatchString(statement) {
						for table := range w.tables {
							if projectMentionsWord(statement, table) {
								w.problems = append(w.problems, ruleProjectPath(fn.source.Path)+" "+fn.name+": cannot inventory "+table+" mutation: "+err.Error())
							}
						}
					}
					continue
				}
				seen := map[string]bool{}
				for _, write := range writes {
					if !w.tables[write.Table] || seen[write.Table] {
						continue
					}
					_, filtered := w.rows[write.Table]
					needsLock := !filtered || slices.Contains(write.Columns, "artifact_id")
					if write.Kind == "insert" {
						needsLock = w.insertMayClear(frame, state, call, index, statement, write.Table)
						if write.Table == "search_term_queue" && !strings.Contains(strings.ToLower(statement), "artifact_id") {
							needsLock = false
						}
					}
					if !state.held && needsLock {
						w.problems = append(w.problems, ruleProjectPath(fn.source.Path)+" "+fn.name+": "+write.Table+" writer runs before an owner or room lock on the path "+strings.Join(w.stack, " > "))
						seen[write.Table] = true
					}
				}
			}
			callees := w.callees(call)
			var passed []*lockFunction
			if w.graph != nil {
				for _, argument := range call.Args {
					passed = append(passed, w.graph.functionValue(argument)...)
				}
			}
			var results []*clearedValue
			resolved := false
			run := func(callee *lockFunction, held bool) bool {
				direct := !slices.Contains(passed, callee)
				context := w.invocation(frame, state, call, callee, direct)
				if later {
					for object, value := range context {
						context[object] = clearedWithoutBooleanLocks(value)
					}
				}
				after, values := w.function(callee, held, context)
				if direct && resolved {
					results = w.joinResults(results, values)
				} else if direct {
					results, resolved = values, true
				}
				return after
			}
			if w.callReturnsError(call) && w.graph != nil {
				allHeld, found := true, false
				for _, callee := range callees {
					if slices.Contains(passed, callee) {
						continue
					}
					allHeld = run(callee, entry) && allHeld
					found = true
				}
				state.held = state.held || found && allHeld
				for _, callback := range passed {
					state.held = run(callback, state.held) || state.held
				}
			} else {
				for _, callee := range callees {
					state.held = run(callee, state.held) || state.held
				}
			}
			frame.results[call] = results
		}
		after := state.held
		if w.callReturnsError(call) {
			state.held = entry
		}
		if transaction && (leaf == "BeginFunc" || leaf == "BeginTxFunc" || leaf == "RetryDeadlock") {
			state = before
			after = before.held
			results := frame.results[call]
			copied := false
			for index, value := range results {
				if cleared := clearedWithoutBooleanLocks(value); cleared != value {
					if !copied {
						results = slices.Clone(results)
						copied = true
					}
					results[index] = cleared
				}
			}
			frame.results[call] = results
		}
		if call == rootCall {
			if later {
				state, onNil = before, before.held
				delete(frame.results, call)
			} else {
				onNil = after
			}
		}
		return false
	})
	if rootCall == nil {
		onNil = state.held
	}
	return state, onNil
}

// R4 fixture dispositions are keyed by declaration, not line number. Every use is inventoried;
// the reason states the concrete old state the fixture reconstructs.
var removedProjectFixtureReasons = map[string]string{
	"internal/dispatch/graphcensus/backfill_projects_test.go TestTheBackfillGivesEveryRowItsNodeAndProject":                "delete ask node: state before graph backfill",
	"internal/dispatch/graphcensus/projects_races_test.go TestAStaleCommentBatchDoesNotRestoreARemovedComment":             "delete comment node: stale batch's removed source",
	"internal/dispatch/graphcensus/sizing_test.go seededDrives":                                                            "clear comment nodes' project: pre-fill state",
	"internal/dispatch/docs/graph_backfill_census_test.go takeTheStoreOff":                                                 "delete block nodes: pre-store census state",
	"internal/dispatch/docs/graph_edges_cutover_test.go unwriteTheStoreOfADocument":                                        "delete block nodes: pre-cutover state",
	"internal/dispatch/api/block_references_test.go putBlocksBeforeTheStore":                                               "delete block nodes: pre-store references",
	"internal/dispatch/refs/block_parent_test.go unwriteTheStore":                                                          "delete block nodes: pre-store parent projection",
	"internal/dispatch/api/going_run_issue_patch_test.go TestAPatchForARunGivesAnIssueWithNoNodeTheNodeTheBackfillGivesIt": "delete issue node: pre-backfill state",
}
var safeProjectFixtureReasons = map[string]string{
	"internal/dispatch/pmdoc/schemanodes/atomic_schema_test.go":                                                                                  "supertag and attribute schema nodes hold no project",
	"internal/dispatch/graphstore/append_only_test.go":                                                                                           "SQL scanner controls, never executed",
	"internal/pgmigrate/scan_test.go":                                                                                                            "SQL scanner controls, never executed",
	"cmd/dispatch/schema_versions_multiprocess_test.go schemaBeforeTaskMetadata":                                                                 "the removed task metadata rows are migration schema nodes with no project",
	"internal/dispatch/api/search_as_of_oracle_test.go cutReadsFewItems":                                                                         "the -7 sentinel selects only nodes this helper inserts without project_key",
	"internal/dispatch/store/question_map_revisions_test.go TestEveryWriteOfAQuestionMapInputMovesItsKeys":                                       "seedGraphNode inserts these nodes without project_key",
	"internal/dispatch/texttreefill/texttreefill_test.go openFill":                                                                               "the removed lens-kind and constraint nodes are migration catalogue rows with no project",
	"internal/dispatch/api/rule_project_source_cache_test.go testCopiedSourceLifetime":                                                           "ownership transitions start from a node with null project_key",
	"internal/dispatch/api/rule_project_source_cache_test.go testCopiedSourceControls":                                                           "absent_owner_bypass deletes only the owner seeded with null project_key",
	"internal/dispatch/api/rule_project_source_cache_test.go testCopiedSourceResolverCalls":                                                      "unheld_primary fills a node seeded with null project_key",
	"internal/dispatch/api/rule_project_triggers_test.go TestMessageAndResultCopiesKeepEveryProjectInput":                                        "the message node's project fill starts from parties only and null project_key",
	"internal/dispatch/api/rule_project_source_test.go everyGraphNodesWriteKeepsItsTuplesCopies":                                                 "SQL scanner controls, never executed",
	"internal/dispatch/api/rule_project_source_test.go TestFixtureRemovalTakesOnlyADirectCopiesOffStoreAsOff":                                    "SQL scanner controls, never executed",
	"internal/dispatch/api/rule_project_source_drives_test.go driveCopiedGraphRefusal":                                                           "the P12 refusal drive compares writing on and off; WithCopiesOff would defeat the refusal control",
	"internal/dispatch/api/rule_project_fill_test.go TestTheFillSetsEachOldRowAndKeepsEachAnswer/the_reset_holds_the_switch_through_its_deletes": "the reset's own transaction takes R1's gate and turns writing and reading off before its delete; that switch is the subject, which WithCopiesOff would replace",
	"internal/dispatch/api/rule_project_fill_test.go TestTheFillSetsEachOldRowAndKeepsEachAnswer/a_switch_off_of_its_own_lets_a_delete_meet_P12": "P12 refusal control: after the watcher's pass turns writing on, the delete must fail with 0A000",
}

func fillsNullGraphProject(sql string) bool {
	return strings.Contains(sql, "project_key is null") || strings.Contains(sql, "coalesce(graph_nodes.project_key")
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
	return columns["kind"] || columns["id"] || columns["project_key"] && !fillsNullGraphProject(sql)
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
			// OpenCopiesOff's own result is the only store the scan proves off: a constructor can
			// ignore an off argument, a method can return another store, and OpenFrom can clone a
			// template whose copies act.
			offHandles := map[*ast.Object]bool{}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				assignment, ok := n.(*ast.AssignStmt)
				if !ok {
					return true
				}
				for index, rhs := range assignment.Rhs {
					call, ok := rhs.(*ast.CallExpr)
					if !ok || index >= len(assignment.Lhs) || functionLeaf(call.Fun) != "OpenCopiesOff" {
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
					if removesProjectNode(sql) && !off && !refusal[subtest] && safeProjectFixtureReasons[path] == "" && safeProjectFixtureReasons[key] == "" && safeProjectFixtureReasons[key+"/"+subtest] == "" {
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
	"cmd/dispatch/processes_test.go tryRegisterOtherBuild":                                                                     "all callers register earlierBuildStamp or baseCommit, never this build",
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
	"internal/dispatch/docs/decision_step_test.go registerTheReleaseBefore":                                                    "the helper registers 'the-release-before'",
	"internal/dispatch/processes/excerpt_registration_test.go insertEarlierBuildProcess":                                       "the helper explicitly inserts 'earlier-build'",
	"internal/dispatch/processes/processes_test.go TestEarlierKeywordSpecVectorsCountsARowOfAnEarlierBuildUntilItIsPruned":     "the fixture is 'A process of the build before this one'",
	"internal/dispatch/api/rule_project_go_writers_test.go testRuleProjectGoWriters":                                           "the open earlier-build arrival holds R1's gate so graphstore must repair after its failed gate try",
	"internal/dispatch/api/rule_project_writer_races_test.go testCopiedProjectCrossingVersions":                                "the uncommitted failed_gate_try arrival is an earlier build holding R1's gate",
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

func TestRequestSQLCallerInputsUsesPassedFunctionInvocation(t *testing.T) {
	t.Parallel()
	const source = `
type continuation struct { suffix string }
func (l *continuation) after(sql string) error {
	s := statement{sql: sql + l.suffix}
	return s.write()
}
func invoke(registration string, after func(string) error, alternative bool) error {
	if alternative { return after("select key from issues") }
	return after("select key from issues")
}
func root(alternative bool) error {
	l := continuation{}
	return invoke("select inherited from priority_members", l.after, alternative)
}
`
	for _, test := range []struct {
		name, replacement string
		hideConsumer      bool
		wantCopied        bool
		wantUnresolved    bool
	}{
		{"arguments come from invocation", "", false, false, false},
		{"all invocation alternatives remain", `if alternative { return after("select inherited from priority_members") }`, false, true, false},
		{"discard is not invocation", `_ = after; return nil`, false, false, true},
		{"consumer source is absent", "", true, false, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			text := source
			if test.replacement != "" {
				if test.wantCopied {
					text = strings.Replace(text, `if alternative { return after("select key from issues") }`, test.replacement, 1)
				} else {
					text = strings.Replace(text, `if alternative { return after("select key from issues") }
	return after("select key from issues")`, test.replacement, 1)
				}
			}
			control := newRequestSQLCallerControl(t, text, "root")
			if test.hideConsumer {
				delete(control.builders, "docs.invoke")
			}
			target := control.graph.named["docs.statement.write"]
			collect := requestSQLCallerInputs(control.graph, control.reached, control.constants, control.builders, control.accepts)
			candidates := control.candidates(target, collect(target)...)
			unresolved, copied, safe := false, false, false
			for _, candidate := range candidates {
				if candidate.Err != nil {
					unresolved = true
					continue
				}
				_, problems := requestCopyCandidateProblems(requestCopyCandidate{SQLCandidate: candidate}, control.class, control.columns)
				copied = copied || len(problems) != 0
				safe = safe || candidate.SQL == "select key from issues"
			}
			if unresolved != test.wantUnresolved || copied != test.wantCopied {
				t.Errorf("passed function = copied %t, unresolved %t; want copied %t, unresolved %t: %+v",
					copied, unresolved, test.wantCopied, test.wantUnresolved, candidates)
			}
			if !test.wantUnresolved && !safe {
				t.Errorf("actual safe invocation was lost: %+v", candidates)
			}
			if test.wantUnresolved && control.accepts(target, collect(target)) {
				t.Error("unproved passed-function invocation was accepted")
			}
		})
	}
}

func TestRequestSQLCallerInputsKeepsMethodValueReceiverKind(t *testing.T) {
	t.Parallel()
	const source = `
type continuation struct { sql string }
func (l RECEIVER) after(_ string) error {
	s := statement{sql: l.sql}
	return s.write()
}
func (l *continuation) drain(after func(string) error) error {
	l.sql = "select inherited from priority_members"
	return after("select key from issues")
}
func root() error {
	l := continuation{sql: "select key from issues"}
	return l.drain(l.after)
}
`
	for _, pointer := range []bool{false, true} {
		name := "value"
		receiver := "continuation"
		if pointer {
			name, receiver = "pointer", "*continuation"
		}
		t.Run(name, func(t *testing.T) {
			control := newRequestSQLCallerControl(t, strings.Replace(source, "RECEIVER", receiver, 1), "root")
			target := control.graph.named["docs.statement.write"]
			collect := requestSQLCallerInputs(control.graph, control.reached, control.constants, control.builders, control.accepts)
			candidates := control.candidates(target, collect(target)...)
			want := "select key from issues"
			if pointer {
				want = "select inherited from priority_members"
			}
			if len(candidates) != 1 || candidates[0].Err != nil || candidates[0].SQL != want {
				t.Errorf("%s method receiver = %+v; want exactly %q at invocation", name, candidates, want)
			}
		})
	}
}

func TestRequestSQLCallerInputsKeepsProvedPreconstructionAbsence(t *testing.T) {
	t.Parallel()
	const source = `
type batch struct{}
func (b *batch) Queue(label, sql string, args ...any) {}
func (s statement) queueWrite(b *batch) { b.Queue("statement", s.sql, s.args...) }
type plan struct { statements []statement }
func (p *plan) add(s statement) { p.statements = append(p.statements, s) }
type ledger struct { queue []func(*batch) error }
func write(l *ledger, step func(*batch) error) error {
	l.queue = append(l.queue, step)
	return nil
}
func (l *ledger) drain() error {
	queue := l.queue
	l.queue = nil
	for _, step := range queue {
		if err := step(&batch{}); err != nil { return err }
	}
	return nil
}
func (p *plan) send(l *ledger) error {
	if len(p.statements) == 0 { return nil }
	return write(l, func(b *batch) error {
		for _, s := range p.statements { s.queueWrite(b) }
		return nil
	})
}
func unknown(p *plan)
type failure struct{}
func (*failure) Error() string { return "failed" }
func root(raw string, a, b, c, d, e, f, g bool) error {
	var l ledger
	var p plan
	PREFIX
	if err := p.send(&l); err != nil { return err }
	return l.drain()
}
`
	for _, test := range []struct {
		name, prefix string
		accept       bool
		want         string
	}{
		{"empty successful plan", "", true, ""},
		{"nonempty invocation", `p.add(statement{sql: "select key from issues"})`, true, "select key from issues"},
		{"safe immediate prefix", `(&batch{}).Queue("prefix", "select key from issues")`, true, "select key from issues"},
		{"forbidden immediate prefix", `(&batch{}).Queue("prefix", "select inherited from priority_members")`, false, "select inherited from priority_members"},
		{"unresolved immediate prefix", `(&batch{}).Queue("prefix", raw)`, false, ""},
		{"mixed unresolved branch", `if a { unknown(&p) }`, false, ""},
		{"mixed unresolved reverse branch", `if !a { unknown(&p) }`, false, ""},
		{"bodyless consumer is not absence", "BODYLESS", false, ""},
		{"missing consumer source is not absence", "MISSING", false, ""},
		{"safe queued prefix is later drained", `
	prior := plan{statements: []statement{{sql: "select key from issues"}}}
	if err := prior.send(&l); err != nil { return err }`, true, "select key from issues"},
		{"forbidden queued prefix is later drained", `
	prior := plan{statements: []statement{{sql: "select inherited from priority_members"}}}
	if err := prior.send(&l); err != nil { return err }`, false, "select inherited from priority_members"},
		{"materialized discarded callback", `
	p.add(statement{sql: "select key from issues"})
	if err := p.send(&l); err != nil { return err }
	l.queue = nil
	p = plan{}`, false, ""},
		{"absence cannot transfer to a later mutated send", `
	if err := p.send(&l); err != nil { return err }
	p.add(statement{sql: "select inherited from priority_members"})`, false, "select inherited from priority_members"},
		{"absence cannot consume another store", `
	var other ledger
	prior := plan{statements: []statement{{sql: "select key from issues"}}}
	if err := prior.send(&other); err != nil { return err }`, false, ""},
		{"program error before construction is not successful execution", `
	fault := &failure{}
	if fault != nil { return fault }`, true, ""},
		{"prior unknown effect", `unknown(&p)`, false, ""},
		{"unsupported loop is not absence", `for raw != "" { raw = "" }`, false, ""},
		{"program error preserves safe preceding SQL", `
	(&batch{}).Queue("prefix", "select key from issues")
	fault := &failure{}
	if fault != nil { return fault }`, true, "select key from issues"},
		{"program error cannot hide forbidden preceding SQL", `
	(&batch{}).Queue("prefix", "select inherited from priority_members")
	fault := &failure{}
	if fault != nil { return fault }`, false, "select inherited from priority_members"},
		{"width refusal is not absence", `
	value := ""
	if a { value += "a" }
	if b { value += "b" }
	if c { value += "c" }
	if d { value += "d" }
	if e { value += "e" }
	if f { value += "f" }
	if g { value += "g" }
	_ = value`, false, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			prefix := test.prefix
			text := source
			if prefix == "BODYLESS" {
				text = strings.Replace(text, `func write(l *ledger, step func(*batch) error) error {
	l.queue = append(l.queue, step)
	return nil
}`, `func write(l *ledger, step func(*batch) error) error`, 1)
			}
			if prefix == "BODYLESS" || prefix == "MISSING" {
				prefix = `p.add(statement{sql: "select key from issues"})`
			}
			control := newRequestSQLCallerControl(t, strings.Replace(text, "PREFIX", prefix, 1), "root")
			if test.prefix == "MISSING" {
				delete(control.builders, "docs.write")
			}
			target := control.graph.named["docs.statement.queueWrite"]
			collect := requestSQLCallerInputs(control.graph, control.reached, control.constants, control.builders, control.accepts)
			inputs := collect(target)
			if accepted := control.accepts(target, inputs); accepted != test.accept {
				t.Errorf("preconstruction coverage accepted = %t, want %t: %+v", accepted, test.accept, control.candidates(target, inputs...))
			}
			candidates := control.candidates(target, inputs...)
			if strings.Contains(test.name, "mixed unresolved") {
				absent, refused := 0, 0
				for _, input := range inputs {
					if control.accepts(target, []any{input}) && len(control.candidates(target, input)) == 0 {
						absent++
					} else {
						refused++
					}
				}
				if absent == 0 || refused == 0 {
					t.Errorf("one input lost a branch outcome: %d absent, %d refused", absent, refused)
				}
			}
			if test.want != "" && !slices.ContainsFunc(candidates, func(candidate sourcetest.SQLCandidate) bool {
				return candidate.Err == nil && candidate.SQL == test.want
			}) {
				t.Errorf("independent/actual SQL %q was lost: %+v", test.want, candidates)
			}
			if test.name == "empty successful plan" && (len(candidates) != 0 || requestSQLCandidatesClean(candidates, control.class, control.columns)) {
				t.Errorf("absence became SQL or changed the empty-candidate guard: %+v", candidates)
			}
		})
	}
}

func TestRequestSQLCallerInputsScanInvalidatesControlFacts(t *testing.T) {
	t.Parallel()
	const docsSrc = `package docs
import "github.com/jackc/pgx/v5"
type queryer interface { Exec(ctx any, sql string, args ...any) }
var q queryer
type batch struct{}
func (b *batch) Queue(sql string) { q.Exec(nil, sql) }
type statement struct{ sql string }
func (s statement) queueWrite(b *batch) { b.Queue(s.sql) }
type plan struct{ statements []statement }
func (p *plan) add(sql string) { p.statements = append(p.statements, statement{sql: sql}) }
type ledger struct{ queue []func(*batch) error }
func write(l *ledger, step func(*batch) error) error {
	l.queue = append(l.queue, step)
	return nil
}
func (l *ledger) runQueue() error {
	for _, step := range l.queue {
		if err := step(&batch{}); err != nil { return err }
	}
	return nil
}
func (p *plan) send(l *ledger) error {
	if len(p.statements) == 0 { return nil }
	return write(l, func(b *batch) error {
		for _, s := range p.statements { s.queueWrite(b) }
		return nil
	})
}
func scanBoolSelectsForbidden(row pgx.Row) error {
	var l ledger
	var p plan
	flag := false
	_ = row.Scan(&flag)
	if flag {
		p.add("select inherited from priority_members")
	} else {
		p.add("select key from issues")
	}
	if err := p.send(&l); err != nil { return err }
	return l.runQueue()
}
func scanPtrNilnessSelectsForbidden(row pgx.Row) error {
	var l ledger
	var p plan
	var v *int64
	_ = row.Scan(&v)
	if v != nil {
		p.add("select inherited from priority_members")
	} else {
		p.add("select key from issues")
	}
	if err := p.send(&l); err != nil { return err }
	return l.runQueue()
}
func scanSafeUnaliasedPassesClean(row pgx.Row) error {
	var l ledger
	var p plan
	var closedMicros *int64
	_ = row.Scan(&closedMicros)
	if closedMicros != nil {
		p.add("select key from issues")
	} else {
		p.add("select title from issues")
	}
	if err := p.send(&l); err != nil { return err }
	return l.runQueue()
}
func multiFieldStructScanSelectsForbidden(row pgx.Row) error {
	var l ledger
	var p plan
	type gate struct { a int64; deleted bool }
	var g gate
	_ = row.Scan(&g.a, &g.deleted)
	if g.deleted {
		p.add("select inherited from priority_members")
	} else {
		p.add("select key from issues")
	}
	if err := p.send(&l); err != nil { return err }
	return l.runQueue()
}
func multiFieldStructScanSafeClean(row pgx.Row) error {
	var l ledger
	var p plan
	type gate struct { a int64; deleted bool }
	var g gate
	_ = row.Scan(&g.a, &g.deleted)
	if g.deleted {
		p.add("select key from issues")
	} else {
		p.add("select title from issues")
	}
	if err := p.send(&l); err != nil { return err }
	return l.runQueue()
}
func aliasedScanDestinationRefused(row pgx.Row) error {
	var l ledger
	var p plan
	flag := false
	ptr := &flag
	_ = ptr
	_ = row.Scan(&flag)
	p.add("select key from issues")
	if err := p.send(&l); err != nil { return err }
	return l.runQueue()
}
`
	graph := sourceInventoryLockGraph(t, map[string]string{
		"github.com/jackc/pgx/v5": "package pgx\ntype Row interface { Scan(dest ...any) error }\n",
		"control/docs":            docsSrc,
	}, "control/docs")
	constants, err := sourcetest.ExactStringConstants(graph.sources)
	if err != nil {
		t.Fatal(err)
	}
	forwarders, params := sourcetest.SQLForwardingExecutors(graph.sources, graph.info)
	builders := sourcetest.StringBuilders(graph.sources, graph.info)
	class := map[string]bool{"priority_members": true}
	columns := map[string]map[string]bool{
		"issues":           {"key": true, "title": true},
		"priority_members": {"priority_id": true, "inherited": true},
	}
	for _, tc := range []struct {
		root        string
		wantAccept  bool
		wantForbid  bool
		wantRefused bool
	}{
		{"scanBoolSelectsForbidden", false, true, false},
		{"scanPtrNilnessSelectsForbidden", false, true, false},
		{"scanSafeUnaliasedPassesClean", true, false, false},
		{"multiFieldStructScanSelectsForbidden", false, true, false},
		{"multiFieldStructScanSafeClean", true, false, false},
		{"aliasedScanDestinationRefused", false, false, true},
	} {
		t.Run(tc.root, func(t *testing.T) {
			control := &requestSQLCallerControl{
				graph: graph, reached: map[*lockFunction]bool{}, constants: constants,
				builders: builders, forwarders: forwarders, forwardedParams: params,
				class: class, columns: columns,
			}
			var reach func(*lockFunction)
			reach = func(fn *lockFunction) {
				if fn == nil || control.reached[fn] {
					return
				}
				control.reached[fn] = true
				for _, call := range ownCalls(fn) {
					for _, callee := range graph.calleesAndPassed(call) {
						reach(callee)
					}
				}
			}
			reach(graph.named["docs."+tc.root])
			target := graph.named["docs.statement.queueWrite"]
			collect := requestSQLCallerInputs(control.graph, control.reached, control.constants, control.builders, control.accepts)
			inputs := collect(target)
			accepted := control.accepts(target, inputs)
			cands := control.candidates(target, inputs...)
			if accepted != tc.wantAccept {
				t.Fatalf("%s: accepted=%t, want %t: %+v", tc.root, accepted, tc.wantAccept, cands)
			}
			sawForbid, sawErr := false, false
			for _, cand := range cands {
				if cand.Err != nil {
					sawErr = true
				}
				if strings.Contains(cand.SQL, "inherited") {
					sawForbid = true
				}
			}
			if tc.wantForbid && !sawForbid {
				t.Fatalf("%s: Scan left stale control fact and missed forbidden SQL: %+v", tc.root, cands)
			}
			if tc.wantRefused && !sawErr {
				t.Fatalf("%s: aliased Scan destination was not refused: %+v", tc.root, cands)
			}
		})
	}
}
