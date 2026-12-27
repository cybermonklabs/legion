// Package lockwaits holds every statement of the Dispatch server whose only work is to take a lock
// to the rule that such a statement lifts only the session's default statement_timeout for its
// wait and keeps any bound its transaction set of its own (cmd/dispatch/doc.go, the lock-wait
// section): it reaches Postgres through a lock-wait helper (helperNames), or by hand, as a Queue
// after a Queue of store.LiftDefaultStatementTimeout or a store.QueueLiftDefaultStatementTimeout,
// on a connection that holds no transaction (docs' lockRoom and stepConn.lock).
//
// The rule reads every non-test Go file of a package under scopeRoots but test support (inScope),
// with the lock functions of the server's migrations (LockFunctions). Its sites are the statements
// package sqltext folds there (each fmt.Sprintf whose format resolves rendered too, and each chain
// that concatenates a local the rule folds rendered once for each value the local can take) that
// take a lock that waits (takesALockThatWaits): an advisory lock but a try, the owner lock function
// at a level that waits, a call whose only work is a lock function of the migrations, a table lock
// with no nowait (lock table and its names, lock and its names with a mode, its names a gap where
// the source fills them at run time, or lock and its names that a semicolon ends; alone, after
// another statement of the same text, or inside SQL), or a row lock with no skip locked or nowait.
// A site is named by its file and its location - its function, by its own name, its package-level
// value, or value.field for a function literal bound to a field of such a value (builderFields) -
// and stands in HelperSites or in the package's lockwaits_exemptions.go, or is reported.
// Each //lockwaits:exempt row names a Go file in that package, a location, a fragment of a lock
// statement and the reason it waits under the role's default. Each lock at that location must be
// named by one row, and each row must name one lock. A row with no matching lock is reported as
// stale, even if its file is gone. A site in both the helper list and the exemption table is reported.
//
// A helper site's claim is checked from the source. In a function, or a field's function literals,
// every call whose arguments carry the text of a lock that waits (argumentTexts) is a helper,
// called by its selector's name or a bare identifier, or a Queue after a lift of the default in the
// same declaration (liftsTheDefault), and each statement of the site is carried by such a call or
// returned. A statement returned makes the function a builder, as store's lockSessionOwnersSQL is,
// and every call of it in scope gives its answer to a helper: as an argument, or as the call a range
// runs over whose element goes only to helpers. In a package-level value that is text, every call
// in scope that carries the value in an argument is a helper: store.QueueLockOwner queuing ownerLock
// with b.Queue is reported. A call is matched to a builder or a value through go/types: in the
// builder's or the value's own package directly, and in a package that imports it through the fact
// (lockBuilder, lockValue) the declaring package's pass exports on an exported function, method or
// value. A field's builder is called through its field, which only its own package can name, so
// it exports no fact.
//
// Its reach is the fold's and two steps more. It reads a lock spelled in a literal, in a chain of
// literals, constants and package-level string variables, or in a Sprintf, wherever it stands, so a
// function that names a lock's constant holds that lock as a site of its own. It folds a local into
// a chain that concatenates it where the local's function declares it once, from a literal or a
// constant, and assigns it only from literals or constants (foldableLocals), as asks'
// heldAnswerStatement holds its row lock in locking. And it reads a select or a perform whose only
// work is a call of a function, in schema public or none, that the migrations define with a body
// that does nothing but take a lock that waits (LockFunctions), as store's lockPriorityMembersQuery
// calls priority_members_lock. What reads a field is beyond it. A value that is not text, as
// store's ownerLockExclusive is, holds its statements in fields (ownerLockLevel{statement:
// ownersLock}) that lockOwnersAt reads, and no call carries their text: the claim
// of such a site rests on review and on its package's lock-wait test. A reference to a value that is
// no call's argument, as that field is, gives the check no call to hold to a helper, and passes. A
// helper-listed function that passes its lock in a local the rule does not fold, a variable that
// holds the whole statement for one, is reported, since no call there carries the text.
//
// These forms of a lock are beyond the rule, each for its reason (cmd/dispatch/doc.go lists them
// too). A bare `lock` and a name, with no mode, no `table` and no `;` (or after another statement,
// with no mode and no `table`), is missed because `lock issues` reads the same as English such as
// `lock owners`. `"lock table " + name` with no mode renders as `lock table` and a gap, which reads
// the same as internal/pgmigrate's own statement-kind text `lock table`. A lock clause held in a
// variable the rule cannot fold (such as one set from a call, a parameter, a range variable, or
// `+=`, or passed to `fmt.Sprintf`), or split across calls such as `strings.Builder` or
// `strings.Join` rather than `+`, renders as a gap or separate literals because its text is known
// only at run time. An advisory or row lock written without `select` or `perform` (such as `values
// (pg_advisory_xact_lock(…))` or `table t for update`), an `owner_lock` call whose mode is not a
// literal `'exclusive'` or `'shared'`, or a lock in a Go string literal broken by a SQL comment is
// missed because the rule requires `select` or `perform` beside those clauses, matches only literal
// `owner_lock` modes, and does not strip SQL comments from Go strings. The rule runs in nogo beside
// each non-race compile of a package (//bazel/go:nogo, internal/lint/analyzers.bzl), and
// code_rules_vet reads its findings under each linux tag set the module's build constraints derive
// (packages/envoy/BUILD.bazel): a file those tag sets and the default build all leave out is read
// by no pass. The migrations' own forms beyond the scan are LockFunctionsIn's (cmd/dispatch/doc.go
// lists them): the server's migrations hold one of them, priority_members_lock_shared()
// (20261206010100_priority_members_fields.up.sql), a lock-only body with control flow (`if …
// else`), which only trigger functions call, directly or through priority_members_trigger_lock, so
// no statement the server's Go code sends takes its lock past the helpers. The server's code holds
// one of these forms, a lock clause passed as a parameter (api/going_grant.go's goingTokenCaller;
// cmd/dispatch/doc.go says more); review, not this rule, holds it and any new one to it.
//
// An exemption's reason is checked as far as its statement shows it (reason.problem): a row lock
// whose answer its caller reads selects data, neither a constant, a bare advisory lock nor a call
// of a lock function; one whose caller reads whether a row answered is a row lock of a constant; a
// lock inside a larger statement is a with; a lock that keeps a bound of its own sits beside a
// statement that sets lock_timeout; a migration's lock wait is in internal/pgmigrate.
//
// Each package that holds a helper site holds a test, in a test file of the package itself, whose
// name ends in PastTheRolesDefault, which holds that package's lock waits past a short role default
// on a real database. nogo vets a package's library alone and, where it has test files of its own,
// its test archive with them, so the rule judges that test only in a pass that holds the package's
// test files: one that holds a helper site and no such test is reported at the package clause of
// its first test file. A helper-site package with no test file of its own has no such pass and is
// not judged; review holds it to the test. That test, and the other Postgres tests of the lock
// waits, stay tests.
package lockwaits

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

// Analyzer reports a waiting lock outside the helpers and the package's lockwaits_exemptions.go,
// a helper-listed lock it cannot see reach a helper, a call that gives a lock to no helper, and a
// stale helper or exemption entry. In a pass that holds a package's test files, it also reports a
// package that holds a helper site but no test whose name ends in PastTheRolesDefault.
var Analyzer = newAnalyzer(HelperSites, LockFunctions)

func newAnalyzer(helperSites map[string][]string, lockFunctions []string) *analysis.Analyzer {
	listed := rules{helperSites: helperSites, lockFunctions: map[string]bool{}}
	for _, function := range lockFunctions {
		listed.lockFunctions[function] = true
	}
	return &analysis.Analyzer{
		Name: "lockwaits",
		Doc: "reports a statement of a non-test file of the Dispatch server that takes a lock that waits outside the lock-wait helpers " +
			"(store.ExecLockWait, store.QueueLockWait, WriteBatch.QueueLockWait) that lockwaits_exemptions.go does not name with its reason, " +
			"a site of lockwaits.HelperSites whose lock reaches no helper, an entry of either list that names no lock, and a package with " +
			"a helper site whose test files declare no test whose name ends in PastTheRolesDefault",
		Requires:  []*analysis.Analyzer{sqltext.Analyzer},
		FactTypes: []analysis.Fact{new(lockBuilder), new(lockValue)},
		Run:       func(pass *analysis.Pass) (any, error) { return nil, listed.run(pass) },
	}
}

type rules struct {
	helperSites   map[string][]string
	lockFunctions map[string]bool
}

type lockBuilder struct {
	Site string
}

func (*lockBuilder) AFact() {}

func (f *lockBuilder) String() string { return "builds the lock of " + f.Site }

type lockValue struct {
	Site string
}

func (*lockValue) AFact() {}

func (f *lockValue) String() string { return "holds the lock of " + f.Site }

type reason string

const (
	rowLockReadsItsAnswer           reason = "a row lock whose answer its caller reads"
	rowLockReadsWhetherARowAnswered reason = "a row lock whose caller reads whether a row answered"
	lockInsideALargerStatement      reason = "a lock inside a larger statement, ahead of the write or the read it guards"
	lockUnderABoundOfItsOwn         reason = "a lock that keeps a bound of its own"
	migrationLockWait               reason = "a migration's lock wait under pgmigrate.LockTimeout"
)

// HelperSites are the sites whose lock reaches Postgres through a lock-wait helper, keyed by
// module-relative file and then by location: a function, a package-level value, or value.field
// (site). Each claim is checked from the source (the package doc says how and how far).
var HelperSites = map[string][]string{
	"cmd/dispatch-seed/term_statistics.go":                           {"lockSearchTermTotalsBeforeSnapshots", "searchTermTotalsLockBeforeSnapshots"},
	"internal/dispatch/access/store.go":                              {"LockGroupName", "lockSlackChannels", "roomForAGroup"},
	"internal/dispatch/api/agent_artifacts.go":                       {"lockAgentArtifacts"},
	"internal/dispatch/api/going_plan_caller.go":                     {"lockGoingWrites"},
	"internal/dispatch/api/inbox_dismiss.go":                         {"inboxDismissLockAgentRoots", "inboxDismissLockAgentThreads", "lockInboxAgentRoots", "lockInboxAgentThreads"},
	"internal/dispatch/api/inbox_read.go":                            {"inboxReadLockThreads", "lockInboxThreads"},
	"internal/dispatch/api/issue_parent.go":                          {"lockDeploymentIssueDependencies", "lockProjectIssueDependencies"},
	"internal/dispatch/api/message_delivery.go":                      {"lockDeliveredMessage", "lockWithdrawnMessages"},
	"internal/dispatch/api/own_dismiss.go":                           {"ownAgentReplyLockRoot", "queueOwnAgentReplyRootLock"},
	"internal/dispatch/api/relay_comment_intent.go":                  {"lockCommentAttemptTx"},
	"internal/dispatch/api/relay_message_intent.go":                  {"lockMessageAttemptTx"},
	"internal/dispatch/api/reply_blocks.go":                          {"queueReplyParentMessageLock"},
	"internal/dispatch/api/session_moves.go":                         {"lockSessionMoves"},
	"internal/dispatch/api/spec_terms.go":                            {"lockSpecTerms"},
	"internal/dispatch/api/state.go":                                 {"lockPersonMarks"},
	"internal/dispatch/boardrank/lock.go":                            {"Lock", "lockKey"},
	"internal/dispatch/cievents/jobs.go":                             {"lockWorkflowJobRows"},
	"internal/dispatch/cievents/lanestart.go":                        {"laneControlLock", "lockLaneControls"},
	"internal/dispatch/cievents/repair_receipts.go":                  {"lockReceiptObject"},
	"internal/dispatch/cievents/runs.go":                             {"lockCheckRunRows"},
	"internal/dispatch/cievents/statuses.go":                         {"lockStatusRows"},
	"internal/dispatch/cievents/suites.go":                           {"lockCheckSuiteRows"},
	"internal/dispatch/cievents/workflow_runs.go":                    {"lockWorkflowRunRows"},
	"internal/dispatch/dashboard/dashboard.go":                       {"lockAssets", "lockAssetsShared"},
	"internal/dispatch/delivery/changes.go":                          {"lockChangesStatement", "queueLockChanges"},
	"internal/dispatch/delivery/ci_merged_heads.go":                  {"lockMergedHeadCI"},
	"internal/dispatch/delivery/stored_attribution.go":               {"lockStoredPullRequestHeads"},
	"internal/dispatch/delivery/deploys.go":                          {"lockDeployProgram"},
	"internal/dispatch/delivery/groups.go":                           {"lockSessionGroups"},
	"internal/dispatch/delivery/pull_request_heads.go":               {"lockHeadLinkReadOf"},
	"internal/dispatch/delivery/window_facts.go":                     {"lockWindowBase"},
	"internal/dispatch/delivery/window_github_readiness_events.go":   {"lockReadinessChecks"},
	"internal/dispatch/delivery/window_github_readiness_policy.go":   {"lockReadinessPolicy", "lockReadinessPolicyShared"},
	"internal/dispatch/delivery/window_reconcile.go":                 {"lockParkableLinkReadsOf", "lockWindowFacts", "windowFactsLock"},
	"internal/dispatch/docs/conditional_edit_queue.go":               {"conditionalEditQueueLock", "lockConditionalEditQueue"},
	"internal/dispatch/docs/copied_asks.go":                          {"lockProjectCopies", "projectCopiesLock"},
	"internal/dispatch/docs/decision_step.go":                        {"lock"},
	"internal/dispatch/docs/new_document.go":                         {"LockProjectArtifacts"},
	"internal/dispatch/docs/persistence.go":                          {"lockDocumentRoom", "lockRoom"},
	"internal/dispatch/docs/room_appends.go":                         {"appendRoomTx"},
	"internal/dispatch/docs/settlement.go":                           {"lockSettlementFence"},
	"internal/dispatch/embedqueue/counts.go":                         {"countsLock", "lockCounts"},
	"internal/dispatch/goingrun/lease.go":                            {"instanceLock", "lockInstanceRuns"},
	"internal/dispatch/goingrun/run.go":                              {"lockPersonRuns", "personLock"},
	"internal/dispatch/graphcensus/backfill_asks.go":                 {"askRowsLock", "lockOwedAsks"},
	"internal/dispatch/graphcensus/backfill_fence.go":                {"lockBlockIndexRow"},
	"internal/dispatch/graphstore/interaction.go":                    {"LockInteraction", "NodeRowLockSQL"},
	"internal/dispatch/graphstore/lens_catalogue.go":                 {"AddLensKind"},
	"internal/dispatch/graphstore/reasoning.go":                      {"planRetarget"},
	"internal/dispatch/graphstore/pointer_check.go":                  {"lockLenses"},
	"internal/dispatch/graphstore/scope.go":                          {"lockScopeNodes"},
	"internal/dispatch/legion/store.go":                              {"QueueLockObservations"},
	"internal/dispatch/legionfacts/feeds.go":                         {"lockCursors"},
	"internal/dispatch/mergebot/mergebotstore/staging.go":            {"lockStagingStarts"},
	"internal/dispatch/mergebot/mergebotstore/staging_half_facts.go": {"lockStagingPullRequests"},
	"internal/dispatch/mergewindow/evaluator_state.go":               {"lockPostBudget"},
	"internal/dispatch/prioritystore/rank.go":                        {"lockRankAllocation"},
	"internal/dispatch/processes/processes.go":                       {"LockRegistry"},
	"internal/dispatch/push/pushstore/subscriptions.go":              {"LockWaits", "lockPerson"},
	"internal/dispatch/refs/excerpts.go":                             {"ClearExcerpts"},
	"internal/dispatch/refs/item_blocks.go":                          {"queueStateLock"},
	"internal/dispatch/refs/pull_request_lock.go":                    {"PullRequestHeadLock", "PullRequestHeadsLock"},
	"internal/dispatch/store/accessrule/access_rule.go":              {"lockSessionOwnersSQL"},
	"internal/dispatch/store/cursor_fill.go":                         {"lockPriorityMembers", "lockPriorityMembersQuery"},
	"internal/dispatch/store/github_link_flow.go":                    {"lockPendingLink"},
	"internal/dispatch/store/github_snippets.go":                     {"lockSnippetCachePublication"},
	"internal/dispatch/store/machine_login_revocations.go":           {"LockMachineLoginApprovals"},
	"internal/dispatch/store/ownerlock.go": {
		"OwnerLockStatement", "OwnersLockShared", "QueueLockOwner", "ownerLock", "ownerLockExclusive",
		"ownerLockShared", "ownersLock", "ownersLockShared"},
	"internal/dispatch/store/pool.go":           {"TakeGraphQLSlot"},
	"internal/dispatch/store/search_items.go":   {"bm25CountsFillLockQuery", "lockBM25CountsFillRows", "lockSearchItems", "lockSearchItemsQuery"},
	"internal/dispatch/textversions/restore.go": {"lockCursorRow"},
}

type exemption struct {
	statement string
	reason    reason
}

const exemptionFile = "lockwaits_exemptions.go"

func loadExemptions(pass *analysis.Pass, within string) map[string]map[string][]exemption {
	table := within + "/" + exemptionFile
	if !inScope(table) {
		return nil
	}
	if strings.HasSuffix(within, "_test") && !slices.ContainsFunc(pass.Files, func(file *ast.File) bool {
		return !strings.HasSuffix(pass.Fset.File(file.Package).Name(), "_test.go")
	}) {
		return nil
	}
	rows := astread.PackageTable(pass, exemptionFile, "//lockwaits:exempt", 4)
	if len(rows) == 0 {
		return nil
	}
	if at, ok := report.SiteOf(pass, rows[0].At); !ok || at.Path != table {
		report.Reportf(pass, rows[0].At, "%s must belong to package %s", exemptionFile, pass.Pkg.Path())
		return nil
	}
	exemptions := make(map[string]map[string][]exemption)
	for _, row := range rows {
		filename, location, statement, why := row.Fields[0], row.Fields[1], row.Fields[2], reason(row.Fields[3])
		if strings.ContainsAny(filename, `/\`) || !strings.HasSuffix(filename, ".go") ||
			strings.HasPrefix(filename, ".") || strings.HasPrefix(filename, "_") ||
			strings.HasSuffix(filename, "_test.go") || filename == exemptionFile {
			report.Reportf(pass, row.At, "%s must name a non-test Go file in its own package, got %q", exemptionFile, filename)
			continue
		}
		name, field, hasField := strings.Cut(location, ".")
		if !token.IsIdentifier(name) || hasField && !token.IsIdentifier(field) {
			report.Reportf(pass, row.At, "%s has invalid location %q; use a declaration name or value.field", exemptionFile, location)
			continue
		}
		switch why {
		case rowLockReadsItsAnswer, rowLockReadsWhetherARowAnswered, lockInsideALargerStatement, lockUnderABoundOfItsOwn, migrationLockWait:
		default:
			report.Reportf(pass, row.At, "%s has unknown reason %q", exemptionFile, why)
			continue
		}
		rel := within + "/" + filename
		byLocation := exemptions[rel]
		if byLocation == nil {
			byLocation = make(map[string][]exemption)
			exemptions[rel] = byLocation
		}
		entries := byLocation[location]
		if slices.ContainsFunc(entries, func(entry exemption) bool { return entry.statement == statement }) {
			report.Reportf(pass, row.At, "%s repeats the SQL fragment %q for %s %s", exemptionFile, statement, filename, location)
			continue
		}
		byLocation[location] = append(entries, exemption{statement: statement, reason: why})
	}
	return exemptions
}

// LockFunctions are the SQL functions the migrations of internal/dispatch/store/migrations define
// whose body, as the latest migration to define it leaves it, takes a lock that waits and does no
// other work (LockFunctionsIn): a select or a perform whose only work is to call one takes a lock
// that waits. The list is sorted, and api's TestTheLockFunctionsAreTheLockWaitsAnalyzersList
// (internal/dispatch/api/lock_wait_functions_test.go) holds it to the migrations, since nogo gives
// an analyzer no file but its package's Go files.
var LockFunctions = []string{"priority_members_lock"}

var scopeRoots = []string{"cmd/dispatch/", "cmd/dispatch-seed/", "internal/dispatch/", "internal/pgmigrate/"}

func inScope(rel string) bool {
	if !slices.ContainsFunc(scopeRoots, func(root string) bool { return strings.HasPrefix(rel, root) }) {
		return false
	}
	for _, directory := range strings.Split(path.Dir(rel), "/") {
		if strings.HasSuffix(directory, "test") || directory == "testdata" || directory == "testlimits" || directory == "benchtime" {
			return false
		}
	}
	return true
}

var pastTheRolesDefaultTest = regexp.MustCompile(`^Test\w*PastTheRolesDefault$`)

type scan struct {
	*reader
	files      []*file
	toAHelper  map[ast.Expr]bool
	rangesOver map[*ast.CallExpr]rangeLoop
	builders   map[types.Object]string
	values     map[types.Object]string
}

func (listed rules) run(pass *analysis.Pass) error {
	within, ok := strings.CutPrefix(pass.Pkg.Path(), report.ModulePath+"/")
	if !ok {
		return nil
	}
	exemptions := loadExemptions(pass, within)
	folded := pass.ResultOf[sqltext.Analyzer].(*sqltext.Result)
	s := &scan{
		reader:     &reader{pass: pass, folded: folded, lockFunctions: listed.lockFunctions},
		toAHelper:  map[ast.Expr]bool{},
		rangesOver: map[*ast.CallExpr]rangeLoop{},
		builders:   map[types.Object]string{},
		values:     map[types.Object]string{},
	}
	byPath := map[string]*ast.File{}
	var tests []*ast.File
	for _, source := range folded.Files {
		if source.Test {
			tests = append(tests, source.Syntax)
			continue
		}
		at, ok := report.SiteOf(pass, source.Syntax.Package)
		if !ok {
			continue
		}
		byPath[at.Path] = source.Syntax
		if inScope(at.Path) {
			s.files = append(s.files, s.readFile(source.Syntax, source.Statements(), at.Path))
		}
	}
	for _, f := range s.files {
		for _, c := range f.calls {
			if c.helper {
				for _, carried := range c.carried {
					s.toAHelper[carried] = true
				}
			}
		}
		for _, loop := range f.ranges {
			s.rangesOver[loop.call] = loop
		}
	}

	found := map[string]map[string]bool{}
	var helperSite *site
	for _, f := range s.files {
		byLocation := map[string][]site{}
		for _, at := range f.sites {
			byLocation[at.location] = append(byLocation[at.location], at)
		}
		for _, location := range slices.Sorted(maps.Keys(byLocation)) {
			sites := byLocation[location]
			if found[f.rel] == nil {
				found[f.rel] = map[string]bool{}
			}
			found[f.rel][location] = true
			helper := slices.Contains(listed.helperSites[f.rel], location)
			entries, exempt := exemptions[f.rel][location]
			switch {
			case helper && exempt:
				report.Reportf(pass, sites[0].at, "%s %s is in lockwaits.HelperSites and in %s: name it in one", f.rel, location, exemptionFile)
			case helper:
				if helperSite == nil {
					helperSite = &sites[0]
				}
				s.checkHelperSite(f, location, sites)
			case exempt:
				s.checkExemptions(f, location, sites, entries)
			default:
				for _, at := range sites {
					report.Reportf(pass, at.at, "%s %s takes a lock that waits, outside the lock-wait helpers and on neither list: %s. "+
						"Send it through store.ExecLockWait, store.QueueLockWait or WriteBatch.QueueLockWait, or name it in %s with its reason",
						at.file, at.location, at.statement, exemptionFile)
				}
			}
		}
	}
	s.checkCalls()

	for _, rel := range slices.Sorted(maps.Keys(listed.helperSites)) {
		if path.Dir(rel) != within {
			continue
		}
		for _, location := range listed.helperSites[rel] {
			if !found[rel][location] {
				report.Absence(pass, declarationOf(byPath[rel], location), "%s %s is in lockwaits.HelperSites, but the rule finds no lock that waits there: drop the entry, or name the site the lock moved to", rel, location)
			}
		}
	}
	for _, rel := range slices.Sorted(maps.Keys(exemptions)) {
		for _, location := range slices.Sorted(maps.Keys(exemptions[rel])) {
			if found[rel][location] {
				continue
			}
			for _, entry := range exemptions[rel][location] {
				report.Absence(pass, declarationOf(byPath[rel], location), "%s", staleExemption(rel, location, entry))
			}
		}
	}

	if helperSite != nil && len(tests) > 0 && !slices.ContainsFunc(tests, declaresALockWaitTest) {
		report.Absence(pass, firstTestClause(pass, tests), "%s holds a site of lockwaits.HelperSites (%s %s), and no test file of package %s itself declares a test whose name ends in PastTheRolesDefault: "+
			"add one that holds its lock waits past the role's default (storetest.RequireLockWaitsPastTheRolesDefault)", within, helperSite.file, helperSite.location, pass.Pkg.Name())
	}
	return nil
}

func firstTestClause(pass *analysis.Pass, tests []*ast.File) token.Pos {
	first := tests[0]
	for _, file := range tests[1:] {
		if pass.Fset.File(file.Package).Name() < pass.Fset.File(first.Package).Name() {
			first = file
		}
	}
	return first.Package
}

func declaresALockWaitTest(file *ast.File) bool {
	return slices.ContainsFunc(file.Decls, func(declared ast.Decl) bool {
		function, ok := declared.(*ast.FuncDecl)
		return ok && function.Recv == nil && pastTheRolesDefaultTest.MatchString(function.Name.Name)
	})
}

func declarationOf(file *ast.File, location string) token.Pos {
	if file == nil {
		return token.NoPos
	}
	name, _, _ := strings.Cut(location, ".")
	if functions := functionDeclarations(file, name); len(functions) > 0 {
		return functions[0].Pos()
	}
	if _, ident, ok := packageValue(file, name); ok {
		return ident.Pos()
	}
	return file.Package
}

func (s *scan) checkHelperSite(f *file, location string, sites []site) {
	at := f.rel + " " + location
	switch sites[0].kind {
	case inAFunction:
		functions := functionDeclarations(f.syntax, location)
		bodies := make([]ast.Node, len(functions))
		for index, function := range functions {
			bodies[index] = function
		}
		if !s.checkFunctions(f, location, sites, bodies) {
			return
		}
		for _, function := range functions {
			if object, ok := s.pass.TypesInfo.Defs[function.Name].(*types.Func); ok {
				s.builders[object] = at
				if object.Exported() {
					s.pass.ExportObjectFact(object, &lockBuilder{Site: at})
				}
			}
		}
	case inAField:
		value, field, _ := strings.Cut(location, ".")
		literals, keys := fieldFunctions(f.syntax, value, field)
		bodies := make([]ast.Node, len(literals))
		for index, literal := range literals {
			bodies[index] = literal
		}
		if !s.checkFunctions(f, location, sites, bodies) {
			return
		}
		for _, key := range keys {
			if object, ok := s.pass.TypesInfo.Uses[key].(*types.Var); ok {
				s.builders[object] = at
			}
		}
	case inAValue:
		value, name, ok := packageValue(f.syntax, location)
		if ok {
			_, ok = s.folded.Text(ast.Unparen(value))
		}
		if !ok {
			return
		}
		object := s.pass.TypesInfo.Defs[name]
		if object == nil {
			return
		}
		s.values[object] = at
		if object.Exported() {
			s.pass.ExportObjectFact(object, &lockValue{Site: at})
		}
	}
}

func (s *scan) checkFunctions(f *file, location string, sites []site, bodies []ast.Node) bool {
	carried, returned := map[string]bool{}, map[string]bool{}
	for _, body := range bodies {
		for _, c := range f.calls {
			if c.call.Pos() < body.Pos() || c.call.Pos() >= body.End() {
				continue
			}
			for _, text := range c.texts {
				if !takesALockThatWaits(text, s.lockFunctions) {
					continue
				}
				carried[text] = true
				if !c.helper {
					report.Reportf(s.pass, c.call.Pos(), "%s %s runs %s through %s, which is not a lock-wait helper", f.rel, location, text, types.ExprString(c.call.Fun))
				}
			}
		}
		var block *ast.BlockStmt
		switch node := body.(type) {
		case *ast.FuncDecl:
			block = node.Body
		case *ast.FuncLit:
			block = node.Body
		}
		if block == nil {
			continue
		}
		ast.Inspect(block, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.FuncLit:
				return false
			case *ast.ReturnStmt:
				for _, result := range node.Results {
					for _, statement := range s.statementsWithin(result, f.locals[body]) {
						returned[statement] = true
					}
				}
			}
			return true
		})
	}
	builder := false
	for _, at := range sites {
		switch {
		case carried[at.statement]:
		case returned[at.statement]:
			builder = true
		default:
			report.Reportf(s.pass, at.at, "%s %s is in lockwaits.HelperSites, but no call there carries its lock and it does not return it, so the rule cannot see it reach a lock-wait helper: %s",
				f.rel, location, at.statement)
		}
	}
	return builder
}

func (s *scan) checkCalls() {
	for _, f := range s.files {
		for _, c := range f.calls {
			if target, ok := s.builderOf(c.call); ok && !s.toAHelper[c.call] {
				loop, ranged := s.rangesOver[c.call]
				if !ranged || len(loop.uses) == 0 || slices.ContainsFunc(loop.uses, func(use *ast.Ident) bool { return !s.toAHelper[use] }) {
					report.Reportf(s.pass, c.call.Pos(), "%s calls %s, which builds the lock of %s, and gives its answer to no lock-wait helper",
						f.rel, types.ExprString(c.call.Fun), target)
				}
			}
			if c.helper {
				continue
			}
			for _, carried := range c.carried {
				if target, ok := s.valueOf(carried); ok {
					report.Reportf(s.pass, c.call.Pos(), "%s passes %s, the lock of %s, to %s, which is not a lock-wait helper",
						f.rel, types.ExprString(carried), target, types.ExprString(c.call.Fun))
				}
			}
		}
	}
}

func (s *scan) builderOf(called *ast.CallExpr) (string, bool) {
	object := calleeObject(s.pass.TypesInfo, called)
	if object == nil {
		return "", false
	}
	if at, ok := s.builders[object]; ok {
		return at, true
	}
	var fact lockBuilder
	if _, isFunc := object.(*types.Func); isFunc && s.imported(object) && s.pass.ImportObjectFact(object, &fact) {
		return fact.Site, true
	}
	return "", false
}

func (s *scan) valueOf(expression ast.Expr) (string, bool) {
	var object types.Object
	switch node := expression.(type) {
	case *ast.Ident:
		object = s.pass.TypesInfo.Uses[node]
	case *ast.SelectorExpr:
		if qualifier, ok := node.X.(*ast.Ident); ok {
			if _, isPackage := s.pass.TypesInfo.Uses[qualifier].(*types.PkgName); isPackage {
				object = s.pass.TypesInfo.Uses[node.Sel]
			}
		}
	}
	if object == nil {
		return "", false
	}
	if at, ok := s.values[object]; ok {
		return at, true
	}
	var fact lockValue
	if s.imported(object) && s.pass.ImportObjectFact(object, &fact) {
		return fact.Site, true
	}
	return "", false
}

func (s *scan) imported(object types.Object) bool {
	return object.Pkg() != nil && object.Pkg() != s.pass.Pkg && report.InModule(object.Pkg().Path())
}

func (s *scan) checkExemptions(f *file, location string, sites []site, entries []exemption) {
	named := make([]int, len(entries))
	for _, at := range sites {
		var naming []string
		var why reason
		for index, entry := range entries {
			if strings.Contains(at.statement, entry.statement) {
				naming = append(naming, strconv.Quote(entry.statement))
				named[index]++
				why = entry.reason
			}
		}
		switch len(naming) {
		case 0:
			report.Reportf(s.pass, at.at, "%s %s takes a lock that waits, outside the lock-wait helpers, and no entry of its location in %s names it: %s. "+
				"Send it through store.ExecLockWait, store.QueueLockWait or WriteBatch.QueueLockWait, or add an entry that names it with its reason",
				at.file, at.location, exemptionFile, at.statement)
		case 1:
			if problem := why.problem(at, f.statements[location], s.lockFunctions); problem != "" {
				report.Reportf(s.pass, at.at, "%s", problem)
			}
		default:
			report.Reportf(s.pass, at.at, "%s %s takes a lock that waits that %d entries of %s name (%s): make each name one statement: %s",
				at.file, at.location, len(naming), exemptionFile, strings.Join(naming, ", "), at.statement)
		}
	}
	for index, entry := range entries {
		switch {
		case named[index] == 0:
			report.Reportf(s.pass, declarationOf(f.syntax, location), "%s", staleExemption(f.rel, location, entry))
		case named[index] > 1:
			report.Reportf(s.pass, declarationOf(f.syntax, location), "%s %s's entry %q in %s names %d locks that wait there: make it name one",
				f.rel, location, entry.statement, exemptionFile, named[index])
		}
	}
}

func staleExemption(file, location string, entry exemption) string {
	return fmt.Sprintf("%s %s is in %s, but the rule finds no lock that waits there that its entry %q names: drop the entry, or name the statement the lock moved to",
		file, location, exemptionFile, entry.statement)
}

func (why reason) problem(at site, statements []string, lockFunctions map[string]bool) string {
	var fault string
	switch why {
	case rowLockReadsItsAnswer:
		if constantSelect.MatchString(at.statement) || strings.HasPrefix(at.statement, "select pg_advisory_") && !strings.Contains(at.statement, " from ") ||
			lockFunctionCall(at.statement, lockFunctions) {
			fault = "it returns no data"
		}
	case rowLockReadsWhetherARowAnswered:
		if !constantSelect.MatchString(at.statement) || !rowLockWaits(at.statement) {
			fault = "it is not a row lock that selects a constant"
		}
	case lockInsideALargerStatement:
		if !strings.HasPrefix(at.statement, "with ") {
			fault = "it is not a with ahead of a write or a read"
		}
	case lockUnderABoundOfItsOwn:
		if !slices.ContainsFunc(statements, setsLockTimeout.MatchString) {
			fault = "nothing beside it sets a lock_timeout"
		}
	case migrationLockWait:
		if !strings.HasPrefix(at.file, "internal/pgmigrate/") {
			fault = "it is outside internal/pgmigrate"
		}
	default:
		fault = "that is not a reason this rule names"
	}
	if fault == "" {
		return ""
	}
	return fmt.Sprintf("%s %s is in %s as %s, but %s: %s", at.file, at.location, exemptionFile, why, fault, at.statement)
}
