package bootwork

//ci:reads packages/envoy/cmd/dispatch/*.go TestEveryFillQueueAndDebtTheServerOwesAtBootIsBootWorkOrOut reads each boot fill and boot pass the server's command starts
//ci:reads packages/envoy/internal/dispatch/api/*.go TestEveryFillQueueAndDebtTheServerOwesAtBootIsBootWorkOrOut reads each leased fill the API runs
//ci:reads packages/envoy/internal/dispatch/store/*.go TestEveryFillQueueAndDebtTheServerOwesAtBootIsBootWorkOrOut reads the table of each cursor fill the store declares

import (
	"context"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// moduleRoot is packages/envoy, which each reason's cited path is under.
	moduleRoot = "../../.."
	// serverCommand is the server's command, which classes each start of background work by the
	// comment above it (main.go's header).
	serverCommand = moduleRoot + "/cmd/dispatch"
	apiDir        = "../api"
	storeDir      = "../store"
)

// startWorks names, for each boot fill and boot pass of serverCommand that leaves work owed once
// the server serves, the Work that reads what it owes. The key is the function that starts it,
// then the call it starts (bootStarts).
var startWorks = map[string]string{
	"openDatabase: buildSearchIndexesAtBoot":            "search_indexes",
	"startSearchIndexBuild: api.RunSearchIndexBuild":    "search_indexes",
	"openDatabase: database.FillDocumentSearch":         "document_search_backfill",
	"openDatabase: database.FillSessionTitles":          "session_titles_backfill",
	"openDatabase: database.FillIssueSessions":          "issue_sessions_fill",
	"startStoreLoops: api.RunEmbeddingProjectKeyFill":   "embeddings_project_key_backfill",
	"startStoreLoops: api.RunMeaningVectorsFill":        "meaning_vectors",
	"startStoreLoops: api.RunSearchItemsFill":           "search_items_fill",
	"startStoreLoops: api.RunIndexRetirement":           "index_retirement",
	"startStoreLoops: api.RunPriorityMembersFill":       "priority_members_fill",
	"startStoreLoops: api.RunIssueResolvedFill":         "issue_resolved_fill",
	"startStoreLoops: api.RunPriorityMembersFieldsFill": "priority_members_fields_fill",
	"startStoreLoops: api.RunPriorityMembersOrderFill":  "priority_members_order_fill",
}

// startsOut are the boot fills and boot passes of serverCommand that leave nothing a later read
// can find owed, each with why.
var startsOut = map[string]string{
	"openDatabase: database.Migrate":             "runs before the process serves, and a failure ends the boot (cmd/dispatch/startup_database.go)",
	"openDatabase: schemanodes.InstallFromStore": "runs before the process serves, and a failure ends the boot (cmd/dispatch/startup_database.go)",
	"openDatabase: delivery.DrainPending": "moves the change rows left pending before the process listens; the rows later writes leave are moved by the hub before each read and by each Legion facts pass, " +
		"which the freeze proof reads as Legion facts debt (internal/dispatch/delivery/changes.go)",
	"openDatabase: decisionStep.Boot": "states every ask an earlier release wrote before the process serves; what the step owes after is its own tally of its last tick, held in memory " +
		"and served as /healthz's decisions_step_owed, which the freeze proof reads there (internal/dispatch/docs/decision_step.go)",
	"buildAppContext: api.RunParentStatusFixAtBoot":      "runs before the process serves and records that it ran (cmd/dispatch/startup_application.go)",
	"buildAppContext: projectowners.EnsureProjectOwners": "runs before the process serves, and the boot refuses while a project has no owner (cmd/dispatch/startup_application.go)",
	"buildAppContext: repairIssueAsks": "repairs, before the process serves, the asks a release older than the withdrawal left, which a build that withdraws leaves none of; " +
		"the interval pass repairs what it leaves (cmd/dispatch/startup_services.go)",
	"prepareServices: retirePlainRefreshTokens": "runs to its bound before the process serves (cmd/dispatch/signin.go)",
	"prepareServices: signIn.Run":               "discovers the sign-in issuer over the network, which writes no table (cmd/dispatch/startup_services.go)",
	"startServiceTokens: serviceTokens.Run":     "discovers the service-token issuer over the network, which writes no table (cmd/dispatch/startup_service_tokens.go)",
	"runDispatch: restoreDecidedWordings":       "runs to its bound before the process serves, and each document's next settlement restores what it leaves (cmd/dispatch/startup_services.go)",
	"runDispatch: fillReviewContentHashes":      "runs to its bound before the process serves, and no loop fills what it leaves (cmd/dispatch/startup_services.go)",
	"startStoreLoops: documentService.RunTaskProgressReconciliation": "runs one boot round and rests: drift its round leaves waits for the next start, so no wait of a running server ends it " +
		"(internal/dispatch/docs/task_progress.go)",
}

// tablesOut are the fill, queue and debt tables of the migrated schema that hold no boot work,
// each with why.
var tablesOut = map[string]string{
	"artifact_version_counts":       "a projection its triggers keep inside each write, which store.FillVersionCounts completes before the process listens (cmd/dispatch/startup_database.go)",
	"document_search":               "a projection its trigger keeps inside each write; its boot fill is document_search_backfill's (internal/dispatch/store/document_search_fill.go)",
	"issue_sessions":                "a projection its triggers keep inside each write; its boot fill is issue_sessions_fill's (internal/dispatch/store/issue_sessions_fill.go)",
	"session_titles":                "a projection its trigger keeps inside each write; its boot fill is session_titles_backfill's (internal/dispatch/store/session_titles_fill.go)",
	"issue_role_session_holders":    "a projection its trigger keeps inside each write (internal/dispatch/store/migrations/20261203183106_issue_role_holders_by_session.up.sql)",
	"legion_current":                "a projection its trigger keeps inside each write (internal/dispatch/store/migrations/20261117022936_legion_current.up.sql)",
	"route_roster_session_projects": "a projection its trigger keeps inside each write (internal/dispatch/store/migrations/20261120020130_route_roster_session_projects.up.sql)",
	"session_reached_projects":      "a projection its triggers keep inside each write (internal/dispatch/store/migrations/20261121150500_route_roster_reached_projects.up.sql)",
	"merge_bot_staging_prefixes":    "the merge bot's staging journal its trigger keeps inside each write (internal/dispatch/store/migrations/20261212234337_merge_bot_staging_prefixes.up.sql)",
	"merge_window_dispatch_changes": "the merge window's journal of Dispatch's changes, which its trigger writes and the journal prune deletes after a day (internal/dispatch/mergewindow/decisions.go)",
	"merge_window_events":           "the merge window's journal its trigger keeps inside each write (internal/dispatch/store/migrations/20261217165232_merge_window_events.up.sql)",
	"merge_window_passes":           "the merge window evaluator's pending pass of a repository, which reads GitHub through the App (internal/dispatch/mergewindow/evaluator.go)",
	"owner_lock_legacy_mark":        "the mark of an earlier build's arrival, which only an earlier build stamps and which ages out of the owner lock's fleet window (internal/dispatch/store/ownerlock.go)",
	"pull_request_reads_owed":       "the pull requests owed a read of GitHub, which no loop of this build reads (internal/dispatch/store/migrations/20261130131123_pull_request_reads_owed.up.sql)",
	"check_states_owed": "the check states settler's marks: a settle reads each check's run from the CI record the listener keeps, and a mark is owed only from its due time " +
		"(internal/dispatch/api/check_states.go)",
	"definitions":                 "Define's side question, which only a call to the model answers (internal/dispatch/api/definitions.go)",
	"delivery_changes_pending":    "the change log's outbox, which the boot moves before the process listens and the hub and each Legion facts pass move after (internal/dispatch/delivery/changes.go)",
	"delivery_reconcile_progress": "the delivery reconcile's place in its reads of GitHub (internal/dispatch/delivery/reconcile.go)",
	"doc_compaction_owed":         "the documents owed a compaction, each due an hour after its room let it go, which the sweep folds on its schedule (internal/dispatch/docs/compaction_sweep.go)",
	"doc_conditional_edit_queue":  "each process's admitted conditional edits of a document, which owe no work (internal/dispatch/docs/conditional_edit_queue.go)",
	"embeddings": "the embedding queue's rows, which only an embedder clears; seed-finish waits for them through the coverage report, and a server with no embedder embeds nothing " +
		"(internal/dispatch/embedqueue/coverage.go)",
	"events":                    "the outbox's record of what each event owes, which only a server with NATS publishes (cmd/dispatch/startup_outbox.go)",
	"legion_event_cursors":      "the Legion state intake's cursor and the whole read it owes a project, which the intake's events off NATS drive (internal/dispatch/legion/whole_read.go)",
	"block_index_event_cursors": "one cursor row for each build, whose object pass only that build's ticks clear, so a build that stopped keeps its mark (internal/dispatch/docs/block_index_roll.go)",
	"search_term_queue": "the term statistics refresh drains it every ten minutes, writes after the boot included: a timer's steady work, which seed-finish waits for through every project's totals, " +
		"written by the tick that drains it (internal/dispatch/api/related_terms.go)",
	"server_process_excerpts_owed_by_document": "process rows: whether each live process reads the excerpts a document owes, which owe no work (internal/dispatch/processes/processes.go)",
	"session_projects_filled":                  "the marker that session_projects is filled, which no loop of this build writes and the visibility rule reads (internal/dispatch/access/access.go)",
}

// TestEveryFillQueueAndDebtTheServerOwesAtBootIsBootWorkOrOut: every boot fill and boot pass the
// server's command starts is read by a Work or left out with its reason; the progress table of
// every leased fill the API runs is a Work's; every fill, queue or debt table of the migrated
// schema (fillQueueDebtTables) is a Work's or left out with its reason; and on that schema every
// Work reads relations that are there.
func TestEveryFillQueueAndDebtTheServerOwesAtBootIsBootWorkOrOut(t *testing.T) {
	database := storetest.Open(t)
	for _, problem := range inventoryProblems(t, testwait.Context(t), database.Pool, serverCommand) {
		t.Error(problem)
	}
}

// TestTheInventoryNamesABootFillAndAQueueTableNoWorkReads plants what a change to the server
// would add: a boot fill in a command's source and a queue table in the schema. The inventory names
// both, so neither list it reads is written by hand.
func TestTheInventoryNamesABootFillAndAQueueTableNoWorkReads(t *testing.T) {
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	if _, err := database.Pool.Exec(ctx, `create table public.planted_owed (id bigint primary key)`); err != nil {
		t.Fatal(err)
	}
	command := t.TempDir()
	if err := os.WriteFile(filepath.Join(command, "planted.go"), []byte(`package main

func (startup *startupState) startPlanted() {
	// Boot fill.
	go api.RunPlantedFill(startup.ctx, startup.database)
}
`), 0o600); err != nil {
		t.Fatal(err)
	}
	problems := strings.Join(inventoryProblems(t, ctx, database.Pool, command), "\n")
	for _, want := range []string{"startPlanted: api.RunPlantedFill", "planted_owed"} {
		if !strings.Contains(problems, want) {
			t.Errorf("the inventory does not name %s, which no Work reads:\n%s", want, problems)
		}
	}
}

// inventoryProblems is each way the boot starts of command, the leased fills of apiDir and the
// fill, queue and debt tables of the schema pool reads disagree with Works and the lists above.
func inventoryProblems(t *testing.T, ctx context.Context, pool *store.Pool, command string) []string {
	t.Helper()
	var problems []string
	worksByName := map[string]Work{}
	tablesWork := map[string]string{}
	for _, work := range Works {
		if _, dup := worksByName[work.Name]; dup {
			problems = append(problems, fmt.Sprintf("two Works are named %s", work.Name))
		}
		worksByName[work.Name] = work
		if len(work.Needs) == 0 || strings.Contains(work.Needs[0], ".") {
			problems = append(problems, fmt.Sprintf("%s: its first need must be a table, which the presence check starts with: %q", work.Name, work.Needs))
		}
		for _, table := range work.Tables {
			tablesWork[table] = work.Name
		}
	}

	starts := bootStarts(t, command)
	if len(starts) == 0 {
		t.Fatalf("UNKNOWN: %s holds no start this test reads as a boot fill or a boot pass", command)
	}
	for _, key := range slices.Sorted(maps.Keys(starts)) {
		work, read := startWorks[key]
		reason, out := startsOut[key]
		switch {
		case read && out:
			problems = append(problems, fmt.Sprintf("%s (%s) is both read by %s and left out (%q)", key, starts[key], work, reason))
		case read:
			if _, ok := worksByName[work]; !ok {
				problems = append(problems, fmt.Sprintf("%s (%s) is read by %s, which is no Work", key, starts[key], work))
			}
		case !out:
			problems = append(problems, fmt.Sprintf("%s (%s) starts a boot fill or a boot pass that no Work reads and no reason leaves out: name its Work in startWorks, or why it leaves nothing owed in startsOut", key, starts[key]))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(startWorks)) {
		if _, ok := starts[key]; !ok {
			problems = append(problems, fmt.Sprintf("startWorks names %s, which %s does not start", key, command))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(startsOut)) {
		if _, ok := starts[key]; !ok {
			problems = append(problems, fmt.Sprintf("startsOut names %s, which %s does not start", key, command))
		}
	}

	for _, fill := range leasedFills(t) {
		if _, ok := tablesWork[fill.table]; !ok {
			problems = append(problems, fmt.Sprintf("%s (%s): the API runs this leased fill and no Work reads its progress table", fill.table, fill.at))
		}
	}

	schema := baseTables(t, ctx, pool)
	candidates := fillQueueDebtTables(t, ctx, pool)
	for _, table := range slices.Sorted(maps.Keys(candidates)) {
		work, read := tablesWork[table]
		reason, out := tablesOut[table]
		switch {
		case read && out:
			problems = append(problems, fmt.Sprintf("%s (%s) is both read by %s and left out (%q)", table, candidates[table], work, reason))
		case !read && !out:
			problems = append(problems, fmt.Sprintf("%s (%s) is a fill, queue or debt table that no Work reads and no reason leaves out: add it to a Work's Tables, or why it holds no boot work to tablesOut", table, candidates[table]))
		}
	}
	for _, table := range slices.Sorted(maps.Keys(tablesOut)) {
		if _, ok := candidates[table]; !ok {
			problems = append(problems, fmt.Sprintf("tablesOut names %s, which is no fill, queue or debt table of the schema", table))
		}
	}
	for _, work := range Works {
		for _, table := range work.Tables {
			if !schema[table] {
				problems = append(problems, fmt.Sprintf("%s reads %s, which is no base table of the schema", work.Name, table))
			}
		}
		present, err := work.Present(ctx, pool)
		if err != nil {
			t.Fatal(err)
		}
		if !present {
			problems = append(problems, fmt.Sprintf("%s needs %q, which the migrated schema does not all hold: it reads nothing owed on this build", work.Name, work.Needs))
		}
	}

	reasons := map[string]string{}
	maps.Copy(reasons, startsOut)
	maps.Copy(reasons, tablesOut)
	for _, name := range slices.Sorted(maps.Keys(reasons)) {
		cited := codeCited.FindAllString(reasons[name], -1)
		if len(cited) == 0 {
			problems = append(problems, fmt.Sprintf("%s is left out with a reason that cites no file of the module: %q", name, reasons[name]))
		}
		for _, path := range cited {
			if _, err := os.Stat(filepath.Join(moduleRoot, path)); err != nil {
				problems = append(problems, fmt.Sprintf("%s is left out with a reason that cites %s, which the module does not hold", name, path))
			}
		}
	}
	return problems
}

// codeCited matches a Go or SQL file a reason cites, by its path under the module.
var codeCited = regexp.MustCompile(`(?:cmd|internal)/[a-z0-9_/]+\.(?:go|up\.sql)`)

// bootStarts reads each boot fill and boot pass in dir's non-test Go, each file as go build
// compiles it for this platform: each statement whose start comment, the last line of the comment
// above it, names one of the two classes (main.go's header). It answers each start's key, the
// function that starts it and then the call it starts, with where it is.
func bootStarts(t *testing.T, dir string) map[string]string {
	t.Helper()
	fset := token.NewFileSet()
	starts := map[string]string{}
	for _, file := range parseNonTestGo(t, fset, dir) {
		name := filepath.Base(fset.Position(file.Package).Filename)
		comments := map[int]string{}
		for _, group := range file.Comments {
			lines := strings.Split(strings.TrimSpace(group.Text()), "\n")
			comments[fset.Position(group.End()).Line] = lines[len(lines)-1]
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				block, ok := node.(*ast.BlockStmt)
				if !ok {
					return true
				}
				for _, stmt := range block.List {
					comment := comments[fset.Position(stmt.Pos()).Line-1]
					if !strings.HasPrefix(comment, "Boot fill") && !strings.HasPrefix(comment, "Boot pass") {
						continue
					}
					call := firstCall(stmt)
					if call == nil {
						t.Fatalf("UNKNOWN: %s:%d: a %q start that calls nothing", name, fset.Position(stmt.Pos()).Line, comment)
					}
					key := fn.Name.Name + ": " + callee(call.Fun)
					if at, dup := starts[key]; dup {
						t.Fatalf("UNKNOWN: %s starts at %s and %s:%d: one key for two starts, which the inventory cannot tell apart", key, at, name, fset.Position(stmt.Pos()).Line)
					}
					starts[key] = name + ":" + strconv.Itoa(fset.Position(stmt.Pos()).Line)
				}
				return true
			})
		}
	}
	return starts
}

// firstCall is the first call node holds, in source order.
func firstCall(node ast.Node) *ast.CallExpr {
	var call *ast.CallExpr
	ast.Inspect(node, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && call == nil {
			call = c
		}
		return call == nil
	})
	return call
}

// callee names what a call calls: a function by its name, a method by its selector.
func callee(expr ast.Expr) string {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return callee(e.X) + "." + e.Sel.Name
	case *ast.ParenExpr:
		return callee(e.X)
	case *ast.CallExpr:
		return callee(e.Fun) + "()"
	}
	return fmt.Sprintf("%T", expr)
}

// leasedFill is one fill the API makes its pass of through one of its two fill loops: its
// progress table and the call that hands it to its loop.
type leasedFill struct{ table, at string }

// leasedFills reads the API for each fill handed to one of the two loops every leased or unleased
// boot fill makes its pass through (api/leased_fill.go): a runLeasedFill call names its progress
// table in its fillLoop's table, and a runUnleasedFill call names a store.CursorFill, whose table
// the store declares. It reads the source because both loops are unexported.
func leasedFills(t *testing.T) []leasedFill {
	t.Helper()
	fset := token.NewFileSet()
	var fills, cursorCalls []leasedFill
	leased := 0
	for _, file := range parseNonTestGo(t, fset, apiDir) {
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			fun, ok := call.Fun.(*ast.Ident)
			if !ok || (fun.Name != "runLeasedFill" && fun.Name != "runUnleasedFill") || len(call.Args) == 0 {
				return true
			}
			at := fset.Position(call.Pos()).String()
			last := call.Args[len(call.Args)-1]
			if fun.Name == "runLeasedFill" {
				leased++
				table, ok := compositeString(last, "table")
				if !ok {
					t.Fatalf("UNKNOWN: %s: a runLeasedFill call whose fillLoop table this test cannot read", at)
				}
				fills = append(fills, leasedFill{table, at})
				return true
			}
			if name, ok := storePointer(last); ok {
				cursorCalls = append(cursorCalls, leasedFill{name, at})
				return true
			}
			t.Fatalf("UNKNOWN: %s: a runUnleasedFill call that names no &store.<CursorFill> this test can read", at)
			return false
		})
	}
	if leased == 0 || len(cursorCalls) == 0 {
		t.Fatalf("UNKNOWN: %s holds %d runLeasedFill and %d runUnleasedFill calls, so its fills were not all read", apiDir, leased, len(cursorCalls))
	}
	cursorFills := map[string]string{}
	for _, file := range parseNonTestGo(t, fset, storeDir) {
		for _, decl := range file.Decls {
			gen, ok := decl.(*ast.GenDecl)
			if !ok || gen.Tok != token.VAR {
				continue
			}
			for _, spec := range gen.Specs {
				value := spec.(*ast.ValueSpec)
				for i, name := range value.Names {
					if i >= len(value.Values) {
						break
					}
					literal, ok := value.Values[i].(*ast.CompositeLit)
					if !ok {
						continue
					}
					if typ, ok := literal.Type.(*ast.Ident); !ok || typ.Name != "CursorFill" {
						continue
					}
					table, ok := compositeString(literal, "table")
					if !ok {
						t.Fatalf("UNKNOWN: %s: a CursorFill whose table this test cannot read", fset.Position(literal.Pos()))
					}
					cursorFills[name.Name] = table
				}
			}
		}
	}
	for _, call := range cursorCalls {
		table, found := cursorFills[call.table]
		if !found {
			t.Fatalf("UNKNOWN: %s hands its loop store.%s, which %s declares as no CursorFill", call.at, call.table, storeDir)
		}
		fills = append(fills, leasedFill{table, call.at})
	}
	return fills
}

// storePointer is the name X of an expression &store.X.
func storePointer(expr ast.Expr) (string, bool) {
	pointer, ok := expr.(*ast.UnaryExpr)
	if !ok || pointer.Op != token.AND {
		return "", false
	}
	selector, ok := pointer.X.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	if pkg, ok := selector.X.(*ast.Ident); !ok || pkg.Name != "store" {
		return "", false
	}
	return selector.Sel.Name, true
}

// parseNonTestGo parses, with its comments, every non-test Go file of dir that go build compiles
// for this platform.
func parseNonTestGo(t *testing.T, fset *token.FileSet, dir string) []*ast.File {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("UNKNOWN: read %s: %v", dir, err)
	}
	var files []*ast.File
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if built, err := build.Default.MatchFile(dir, name); err != nil || !built {
			if err != nil {
				t.Fatalf("UNKNOWN: read the build constraints of %s/%s: %v", dir, name, err)
			}
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(dir, name), nil, parser.ParseComments|parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("UNKNOWN: parse %s/%s: %v", dir, name, err)
		}
		files = append(files, file)
	}
	return files
}

// compositeString is the string literal that the composite literal expr gives its field key.
func compositeString(expr ast.Expr, key string) (string, bool) {
	literal, ok := expr.(*ast.CompositeLit)
	if !ok {
		return "", false
	}
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		if name, ok := pair.Key.(*ast.Ident); !ok || name.Name != key {
			continue
		}
		value, ok := pair.Value.(*ast.BasicLit)
		if !ok || value.Kind != token.STRING {
			return "", false
		}
		text, err := strconv.Unquote(value.Value)
		return text, err == nil
	}
	return "", false
}

// baseTables is every table of public that is no partition of another.
func baseTables(t *testing.T, ctx context.Context, pool *store.Pool) map[string]bool {
	t.Helper()
	rows, err := pool.Query(ctx, `select c.relname from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p') and not c.relispartition`)
	if err != nil {
		t.Fatalf("UNKNOWN: list the tables of public: %v", err)
	}
	defer rows.Close()
	tables := map[string]bool{}
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		tables[name] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return tables
}

// fillQueueDebtTables reads, from the schema the migrations made, each table that holds a fill's
// progress, a queue or a debt, with what says so: a name the server gives such a table (a suffix of
// fillQueueDebtName), rows a trigger function writes inside another table's write (the way a
// write owes work to a loop), or a column that marks owed work (owed or pending as a word of its
// name).
func fillQueueDebtTables(t *testing.T, ctx context.Context, pool *store.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(ctx, `
		with tables as (
			select c.relname as name, c.oid from pg_class c join pg_namespace n on n.oid = c.relnamespace
			where n.nspname = 'public' and c.relkind in ('r', 'p') and not c.relispartition
		), named as (
			select name, 'its name' as why from tables where name ~ $1
		), fed as (
			select distinct lower(m[1]) as name, 'a trigger function writes it' as why
			from pg_proc p join pg_namespace n on n.oid = p.pronamespace,
			     regexp_matches(p.prosrc, 'insert\s+into\s+(?:public\.)?([a-z_0-9]+)', 'gi') as m
			where n.nspname = 'public' and p.prorettype = 'trigger'::regtype
		), marked as (
			select t.name, 'its column ' || a.attname as why from tables t
			join pg_attribute a on a.attrelid = t.oid and a.attnum > 0 and not a.attisdropped
			where a.attname ~ '(^|_)(owed|pending)(_|$)'
		)
		select u.name, string_agg(u.why, ', ' order by u.why) from (
			select * from named union all select * from fed union all select * from marked
		) u where u.name in (select name from tables) group by u.name`, fillQueueDebtName)
	if err != nil {
		t.Fatalf("UNKNOWN: read the fill, queue and debt tables: %v", err)
	}
	defer rows.Close()
	tables := map[string]string{}
	for rows.Next() {
		var name, why string
		if err := rows.Scan(&name, &why); err != nil {
			t.Fatal(err)
		}
		tables[name] = why
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(tables) == 0 {
		t.Fatal("UNKNOWN: the schema holds no fill, queue or debt table by this reading")
	}
	return tables
}

// fillQueueDebtName matches the names the server gives a fill's progress table, a queue and a
// table of debts.
const fillQueueDebtName = `_(owed|queue|pending|fill|backfill|filled|rebuild|deltas|repairs|progress)$|_owed_`
