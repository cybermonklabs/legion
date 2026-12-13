package sourcetest

import (
	"go/ast"
	"go/importer"
	"go/types"
	"slices"
	"strings"
	"testing"
)

func TestSQLCandidatesUseBuilderArgumentsAtTheirCallsites(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
const tail = ") select issue_key from scoped"
func scoped(rows string) string { return "with scoped as materialized (" + rows + tail }
func read() { query(scoped("select issue_key from priority_members")) }
func forbidden() { query(scoped("select issue_key, inherited from priority_members")) }
func unresolved(rows string) { query(scoped(rows)) }
func owner() { switched(func() { query(scoped("select rule_projects from priority_members")) }) }
func fragment() { _ = "fragment as (" + scoped("select issue_key, inherited from priority_members") + ")" }
func composed() { query("with fragment as (" + scoped("select issue_key, inherited from priority_members") + ") select issue_key from fragment") }
`,
	})
	constants, err := StringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	builders := StringBuilders(sources)
	for _, declared := range sources[0].File.Decls {
		fn, ok := declared.(*ast.FuncDecl)
		if !ok {
			continue
		}
		candidates := SQLCandidatesIn(fn.Body, "reader", constants, builders)
		switch fn.Name.Name {
		case "scoped", "owner", "fragment":
			if len(candidates) != 0 {
				t.Errorf("%s has %d standalone candidates, want none", fn.Name, len(candidates))
			}
		case "read", "forbidden", "composed":
			if len(candidates) != 1 {
				t.Fatalf("%s has %d candidates, want one", fn.Name, len(candidates))
			}
			candidate := candidates[0]
			if candidate.Err != nil {
				t.Fatalf("%s: %v", fn.Name, candidate.Err)
			}
			problems, err := CopyReads(candidate.SQL, map[string]bool{"priority_members": true}, nil, nil)
			if err != nil {
				t.Fatalf("%s: %v: %s", fn.Name, err, candidate.SQL)
			}
			if got := len(problems) > 0; got != (fn.Name.Name != "read") {
				t.Errorf("%s copy reads = %v", fn.Name, problems)
			}
		case "unresolved":
			if len(candidates) != 1 || candidates[0].Err == nil {
				t.Errorf("unresolved builder argument must remain an error: %+v", candidates)
			}
		}
	}
}

func TestStringTextExpandsNestedBuildersWithoutDroppingUnknowns(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
func projection(alias string) string { return alias + ".issue_key" }
func selection(alias, predicate string) string { return "select " + projection(alias) + " from priority_members " + alias + " where " + predicate }
`,
	})
	builders := StringBuilders(sources)
	for _, test := range []struct {
		name, call, want string
		wantError        bool
	}{
		{"base projection", `selection("m", "m.own")`, "select m.issue_key from priority_members m where m.own", false},
		{"copy predicate", `selection("m", "m.inherited")`, "select m.issue_key from priority_members m where m.inherited", false},
		{"unknown argument", `selection("m", runtimePredicate())`, "select m.issue_key from priority_members m where ", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := requestFixtureSources(t, map[string]string{"reader/call.go": "package reader; var sql = " + test.call})
			expression := fixture[0].File.Decls[0].(*ast.GenDecl).Specs[0].(*ast.ValueSpec).Values[0]
			text, err := StringText(expression, "reader", nil, builders)
			if (err != nil) != test.wantError || strings.TrimSpace(text) != strings.TrimSpace(test.want) {
				t.Errorf("StringText = %q, %v; want %q, error=%t", text, err, test.want, test.wantError)
			}
		})
	}
}

func TestSQLCandidatesCheckAClosureInItsOwnExecutionContext(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
func read() { transaction(func() { query("select to_jsonb(m) from priority_members m") }) }
`,
	})
	fn := sources[0].File.Decls[0].(*ast.FuncDecl)
	var closure *ast.FuncLit
	ast.Inspect(fn.Body, func(node ast.Node) bool {
		if literal, ok := node.(*ast.FuncLit); ok {
			closure = literal
			return false
		}
		return true
	})
	if closure == nil {
		t.Fatal("fixture has no closure")
	}
	candidates := SQLCandidatesIn(closure.Body, "reader", nil, nil)
	if len(candidates) != 1 || candidates[0].Err != nil {
		t.Fatalf("closure candidates = %+v", candidates)
	}
	problems, err := CopyReads(candidates[0].SQL, map[string]bool{"priority_members": true}, nil, nil)
	if err != nil || len(problems) == 0 {
		t.Fatalf("closure whole-row read = %v, %v", problems, err)
	}
}

func TestSQLCandidatesDoNotHoistQueryResultsOrStructFieldsIntoSQL(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
func selected(column string) string { return "select " + column + " from priority_members" }
func chained() { query.QueryRow(ctx, selected("inherited")).Scan(&value) }
func keyed() { _ = specification{SQL: selected("inherited")} }
`,
	})
	builders := StringBuilders(sources)
	for _, declared := range sources[0].File.Decls[1:] {
		fn := declared.(*ast.FuncDecl)
		candidates := SQLCandidatesIn(fn.Body, "reader", nil, builders)
		if len(candidates) != 1 || candidates[0].Err != nil {
			t.Fatalf("%s candidates = %+v", fn.Name, candidates)
		}
		problems, err := CopyReads(candidates[0].SQL, map[string]bool{"priority_members": true}, nil, nil)
		if err != nil || len(problems) == 0 {
			t.Errorf("%s inherited read = %v, %v", fn.Name, problems, err)
		}
	}
}

func TestSQLCandidatesSeparateExecutableArgumentsFromBoundData(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
type row interface { Scan(...any) }
type queryer interface { QueryRow(ctx any, sql string, args ...any) row }
var q queryer
func copiedData() string { return "select inherited from priority_members" }
func data() { q.QueryRow(nil, "select issue_key from priority_members where issue_key = $1", copiedData()).Scan() }
func sideEffectData() string {
	q.QueryRow(nil, "select inherited from priority_members").Scan()
	return "select issue_key from priority_members"
}
func forbidden() { q.QueryRow(nil, "select inherited from priority_members").Scan() }
func dynamic(sql string) { q.QueryRow(nil, sql).Scan() }
func nested() { q.QueryRow(nil, "select issue_key from priority_members where issue_key = $1", q.QueryRow(nil, "select inherited from priority_members")).Scan() }
`,
	})
	info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
	config := types.Config{}
	if _, err := config.Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	for _, declared := range sources[0].File.Decls {
		fn, ok := declared.(*ast.FuncDecl)
		if !ok {
			continue
		}
		candidates := SQLCandidatesIn(fn.Body, "reader", nil, StringBuilders(sources), info)
		if fn.Name.Name == "copiedData" {
			if len(candidates) != 0 {
				t.Errorf("bound-data producer was treated as executable SQL: %+v", candidates)
			}
			continue
		}
		if fn.Name.Name == "dynamic" {
			if len(candidates) != 1 || candidates[0].Err == nil {
				t.Errorf("unresolved executable argument = %+v", candidates)
			}
			continue
		}
		wantCandidates := 1
		if fn.Name.Name == "nested" {
			wantCandidates = 2
		}
		if len(candidates) != wantCandidates {
			t.Fatalf("%s has %d candidates, want %d", fn.Name, len(candidates), wantCandidates)
		}
		forbidden := false
		for _, candidate := range candidates {
			if candidate.Err != nil {
				t.Fatalf("%s: %v", fn.Name, candidate.Err)
			}
			problems, err := CopyReads(candidate.SQL, map[string]bool{"priority_members": true}, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			forbidden = forbidden || len(problems) > 0
		}
		if forbidden != (fn.Name.Name != "data") {
			t.Errorf("%s forbidden = %t", fn.Name, forbidden)
		}
	}
}

func TestStringTextExpandsFormattingAndQuotedStringBuilders(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
func quoted(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
func selected(value string) string { return fmt.Sprintf("select issue_key from priority_members where issue_key = %s", quoted(value)) }
func read() { query(selected("a' rule_project")) }
`,
	})
	fn := sources[0].File.Decls[2].(*ast.FuncDecl)
	candidates := SQLCandidatesIn(fn.Body, "reader", nil, StringBuilders(sources))
	if len(candidates) != 1 || candidates[0].Err != nil {
		t.Fatalf("formatted candidates = %+v", candidates)
	}
	if want := "select issue_key from priority_members where issue_key = 'a'' rule_project'"; candidates[0].SQL != want {
		t.Errorf("formatted SQL = %q, want %q", candidates[0].SQL, want)
	}
	problems, err := CopyReads(candidates[0].SQL, map[string]bool{"priority_members": true}, nil, nil)
	if err != nil || len(problems) != 0 {
		t.Errorf("quoted data copy reads = %v, %v", problems, err)
	}
}

func TestSQLDispatchesKeepConsumerAndSendingGateProvenance(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
func identity(sql string) string { return sql }
func read(summary bool) {
	query := walking
	fast := priorityMembersSeen()
	stored := false
	if fast { stored = priorityMembersFilled() } else { stored = priorityMemberProjectsFilled() }
	if stored {
		query = joining
		if priorityMembersFieldsFilled() {
			query = identity(storedQuery) + ""
			if !fast { query = restricted }
		}
	}
	q.QueryRow(ctx, query)
}
`,
	})
	constants := map[string]string{
		"reader.walking":     "select issue_key from priority_members",
		"reader.joining":     "select issue_key from priority_members where own",
		"reader.storedQuery": "select inherited from priority_members",
		"reader.restricted":  "select issue_key from priority_members where own is not null",
	}
	fn := sources[0].File.Decls[1].(*ast.FuncDecl)
	for mask := range 16 {
		inputs := map[string]bool{
			"reader.priorityMembersSeen":          mask&1 != 0,
			"reader.priorityMembersFilled":        mask&2 != 0,
			"reader.priorityMemberProjectsFilled": mask&4 != 0,
			"reader.priorityMembersFieldsFilled":  mask&8 != 0,
		}
		dispatches := SQLDispatches(fn.Body, "reader", constants, StringBuilders(sources), inputs, nil)
		if len(dispatches) != 1 || dispatches[0].Err != nil {
			t.Fatalf("inputs=%v: dispatches=%+v", inputs, dispatches)
		}
		want := "reader.walking"
		member := inputs["reader.priorityMembersFilled"]
		if !inputs["reader.priorityMembersSeen"] {
			member = inputs["reader.priorityMemberProjectsFilled"]
		}
		if member {
			want = "reader.joining"
			if inputs["reader.priorityMembersFieldsFilled"] {
				want = "reader.storedQuery"
				if !inputs["reader.priorityMembersSeen"] {
					want = "reader.restricted"
				}
			}
		}
		if dispatches[0].Consumer != want || dispatches[0].SQL != constants[want] {
			t.Errorf("inputs=%v: got %+v, want consumer %s", inputs, dispatches[0], want)
		}
	}
}

func TestSQLReturnsFollowTheStoredListingSelectionGate(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
func source(namesAdvances bool) string {
	switch {
	case !namesAdvances || !readsPriorityMembers():
		return walking
	case !issueResolvedFilled():
		return stored
	}
	return resolved
}
`,
	})
	constants := map[string]string{"reader.walking": "walk", "reader.stored": "stored", "reader.resolved": "resolved"}
	fn := sources[0].File.Decls[0].(*ast.FuncDecl)
	for mask := range 8 {
		inputs := map[string]bool{
			"namesAdvances":               mask&1 != 0,
			"reader.readsPriorityMembers": mask&2 != 0,
			"reader.issueResolvedFilled":  mask&4 != 0,
		}
		returned := SQLReturns(fn.Body, "reader", constants, nil, inputs, nil)
		want := "reader.walking"
		if inputs["namesAdvances"] && inputs["reader.readsPriorityMembers"] {
			want = "reader.stored"
			if inputs["reader.issueResolvedFilled"] {
				want = "reader.resolved"
			}
		}
		if len(returned) != 1 || returned[0].Consumer != want || returned[0].Err != nil {
			t.Errorf("inputs=%v: returned %+v, want %s", inputs, returned, want)
		}
	}
}

func TestStringTextKeepsLocalConstantsAndParallelAssignments(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
func selected(column string) string {
	const relation = "priority_members"
	left, right := "select ", " from " + relation
	left, right = right, left
	return right + column + left
}
func read() { query(selected("inherited")) }
`,
	})
	fn := sources[0].File.Decls[1].(*ast.FuncDecl)
	candidates := SQLCandidatesIn(fn.Body, "reader", nil, StringBuilders(sources))
	if len(candidates) != 1 || candidates[0].Err != nil {
		t.Fatalf("locally assembled candidates = %+v", candidates)
	}
	problems, err := CopyReads(candidates[0].SQL, map[string]bool{"priority_members": true}, nil, nil)
	if err != nil || len(problems) == 0 {
		t.Errorf("locally assembled inherited read = %v, %v", problems, err)
	}
}

func TestExactStringConstantsRejectIncompleteTransitiveFragments(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
func identity(sql string) string { return sql }
func selected(column string) string { return "select " + column + " from priority_members" }
var incomplete = "select issue_key from priority_members where " + runtimeCondition()
var transitive = identity(incomplete)
var complete = selected("inherited")
func read() { q.QueryRow(ctx, transitive) }
`,
	})
	constants, err := ExactStringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	problems, err := CopyReads(constants["reader.complete"], map[string]bool{"priority_members": true}, nil, nil)
	if err != nil || len(problems) == 0 {
		t.Fatalf("complete assembled constant = %v, %v", problems, err)
	}
	fn := sources[0].File.Decls[5].(*ast.FuncDecl)
	call := fn.Body.List[0].(*ast.ExprStmt).X.(*ast.CallExpr)
	if sql, err := StringText(call.Args[1], "reader", constants, StringBuilders(sources)); err == nil {
		t.Errorf("incomplete transitive SQL was accepted as %q", sql)
	}
}

func TestSQLForwardingExecutorsAndFlowCheckCallersAndBranches(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
type row interface { Scan(...any) }
type queryer interface { QueryRow(ctx any, sql string, args ...any) row }
var q queryer
func run(sql string) { q.QueryRow(nil, sql).Scan() }
func runWithOwnSQL(sql string) {
	q.QueryRow(nil, sql).Scan()
	q.QueryRow(nil, "select inherited from priority_members").Scan()
}
func callerClean(lock bool) {
	var locking string
	if lock {
		locking += " for no key update"
	}
	run("select issue_key from priority_members" + locking)
}
func callerForbidden() { run("select inherited from priority_members") }
func callerDynamic(sql string) { run(sql) }
func callerChain(sql string) { callerDynamic(sql) }
func callerMixed(sql string) {
	q.QueryRow(nil, sql).Scan()
	run(sql)
}
func callerBranch(sql string, clean bool) {
	if clean { run("select issue_key from priority_members") } else { run(sql) }
}
func runtimeSQL() string { panic("runtime") }
func callerRuntime() { run(runtimeSQL()) }
func splice(where string) { q.QueryRow(nil, "select issue_key from priority_members where " + where).Scan() }
`,
	})
	info := &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	config := types.Config{}
	if _, err := config.Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	builders := StringBuilders(sources)
	forwarders, forwardedParams := SQLForwardingExecutors(sources, info)
	for _, name := range []string{"run", "runWithOwnSQL", "callerDynamic", "callerChain", "callerMixed", "callerBranch"} {
		if index, ok := forwarders["reader."+name]; !ok || index != 0 {
			t.Fatalf("forwarders missing SQL parameter of reader.%s: %v", name, forwarders)
		}
	}
	if _, ok := forwarders["reader.splice"]; ok {
		t.Fatalf("non-passthrough splice falsely marked as forwarder: %v", forwarders)
	}
	for _, declared := range sources[0].File.Decls {
		fn, ok := declared.(*ast.FuncDecl)
		if !ok {
			continue
		}
		candidates := SQLCandidatesWithFlow(fn.Body, "reader", nil, builders, info, forwarders, forwardedParams[fn.Body])
		switch fn.Name.Name {
		case "run":
			if len(candidates) != 0 {
				t.Errorf("forwarding wrapper produced local candidates: %+v", candidates)
			}
		case "callerClean":
			if len(candidates) != 2 {
				t.Fatalf("callerClean candidates = %+v, want 2 branches", candidates)
			}
			for _, candidate := range candidates {
				if candidate.Err != nil {
					t.Fatalf("callerClean: %v", candidate.Err)
				}
				problems, err := CopyReads(candidate.SQL, map[string]bool{"priority_members": true}, nil, nil)
				if err != nil || len(problems) != 0 {
					t.Errorf("callerClean copy reads = %v, %v", problems, err)
				}
			}
		case "callerForbidden", "runWithOwnSQL":
			if len(candidates) != 1 || candidates[0].Err != nil {
				t.Fatalf("%s candidates = %+v", fn.Name, candidates)
			}
			problems, err := CopyReads(candidates[0].SQL, map[string]bool{"priority_members": true}, nil, nil)
			if err != nil || len(problems) == 0 {
				t.Errorf("%s missed inherited read: %v, %v", fn.Name, problems, err)
			}
		case "callerDynamic", "callerChain", "callerMixed", "callerRuntime", "splice":
			if len(candidates) != 1 || candidates[0].Err == nil {
				t.Errorf("%s must fail assembly: %+v", fn.Name, candidates)
			}
		case "callerBranch":
			if len(candidates) != 2 {
				t.Fatalf("callerBranch candidates = %+v, want one candidate per branch", candidates)
			}
			resolved, unresolved := 0, 0
			for _, candidate := range candidates {
				if candidate.Err != nil {
					unresolved++
				} else if candidate.SQL == "select issue_key from priority_members" {
					resolved++
				} else {
					t.Errorf("callerBranch fabricated SQL: %+v", candidate)
				}
				if candidate.Call == nil || candidate.Arg == nil {
					t.Errorf("callerBranch lost its executable callsite: %+v", candidate)
				}
			}
			if resolved != 1 || unresolved != 1 {
				t.Errorf("callerBranch resolved=%d, unresolved=%d; want one of each", resolved, unresolved)
			}
		}
		if fn.Name.Name != "run" && fn.Name.Name != "callerDynamic" {
			continue
		}
		for _, sql := range []string{"select issue_key from priority_members", "select inherited from priority_members"} {
			bound := SQLCandidatesWithFlow(fn.Body, "reader", nil, builders, info, forwarders, forwardedParams[fn.Body], map[string]string{"sql": sql})
			if len(bound) != 1 || bound[0].Err != nil || bound[0].SQL != sql || bound[0].Call == nil || bound[0].Arg == nil {
				t.Errorf("%s lost its bound caller SQL %q: %+v", fn.Name, sql, bound)
			}
		}
		invalid := SQLCandidatesWithFlow(fn.Body, "reader", nil, builders, info, forwarders, forwardedParams[fn.Body], map[string]string{"missing": "select issue_key from priority_members"})
		if len(invalid) != 1 || invalid[0].Err == nil {
			t.Errorf("%s accepted a missing initial SQL parameter: %+v", fn.Name, invalid)
		}
	}
}

func TestSQLFlowExpandsMultiReturnHelpersWithoutInventingRuntimeSQL(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
type row interface { Scan(...any) }
type queryer interface { QueryRow(ctx any, sql string, args ...any) row }
var q queryer
func storedKind(kind string) string { panic("resolved by the real producer") }
func storedNode(kind, address string) (join, columns string) {
	return StoredNodeJoin("'" + storedKind(kind) + "'", address)
}
func StoredNodeJoin(kind, address string) (join, columns string) {
	join = "priority_members m cross join (select " + address + "::text) bound"
	columns = "m.issue_key"
	if kind == "'copy'" { columns = "m.inherited" }
	return
}
func branch(copy bool) (join, columns string) {
	if copy { return "priority_members m", "m.inherited" }
	return "issues i", "i.key"
}
func statement(kind, address string) string {
	join, columns := storedNode(kind, address)
	return "select " + columns + " from " + join
}
func direct() { q.QueryRow(nil, statement("copy", "$1")) }
func safe() {
	join, columns := storedNode("base", "$1")
	q.QueryRow(nil, "select " + columns + " from " + join)
}
func forbidden() {
	var join, columns = storedNode("copy", "$1")
	join, columns = columns, join
	q.QueryRow(nil, "select " + join + " from " + columns)
}
func alternatives(copy bool) {
	join, columns := branch(copy)
	q.QueryRow(nil, "select " + columns + " from " + join)
}
func runtime() string {
	var sql string
	q.QueryRow(nil, "select issue_key from priority_members").Scan(&sql)
	return sql
}
func unresolved() {
	join, columns := storedNode("base", runtime())
	q.QueryRow(nil, "select " + columns + " from " + join)
}
func runtimeRow() {
	var sql string
	q.QueryRow(nil, "select issue_key from priority_members").Scan(&sql)
	q.QueryRow(nil, sql)
}
func arbitraryParam(raw string) {
	param := func(value string) string { return value }
	q.QueryRow(nil, "select issue_key from priority_members where " + param(raw))
}
func shadowedProducer() {
	storedKind := func(kind string) string { return runtime() }
	q.QueryRow(nil, "select issue_key from priority_members where " + storedKind("base"))
}
func shadowed(sql string) {
	query := "select issue_key from priority_members"
	if true { query := sql; q.QueryRow(nil, query) }
	q.QueryRow(nil, query)
}
`,
	})
	info := &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	constants := map[string]string{
		`reader.call:storedKind("base")`: "base",
		`reader.call:storedKind("copy")`: "copy",
	}
	builders := StringBuilders(sources)
	for _, declared := range sources[0].File.Decls {
		fn, ok := declared.(*ast.FuncDecl)
		if !ok {
			continue
		}
		switch fn.Name.Name {
		case "direct", "safe", "forbidden", "alternatives", "unresolved", "runtimeRow", "arbitraryParam", "shadowedProducer", "shadowed":
		default:
			continue
		}
		candidates := SQLCandidatesWithFlow(fn.Body, "reader", constants, builders, info, nil, "")
		if fn.Name.Name == "direct" {
			call := fn.Body.List[0].(*ast.ExprStmt).X.(*ast.CallExpr)
			text, err := StringText(call.Args[1], "reader", constants, builders)
			if err != nil || len(candidates) != 1 || text != candidates[0].SQL {
				t.Fatalf("StringText multi-return expansion = %q, %v; flow candidates = %+v", text, err, candidates)
			}
		}
		want := 1
		if fn.Name.Name == "alternatives" || fn.Name.Name == "shadowed" || fn.Name.Name == "runtimeRow" {
			want = 2
		}
		if len(candidates) != want {
			t.Fatalf("%s candidates = %+v, want %d", fn.Name, candidates, want)
		}
		var rejected, forbidden int
		for _, candidate := range candidates {
			if candidate.Err != nil {
				rejected++
				continue
			}
			problems, err := CopyReads(candidate.SQL, map[string]bool{"priority_members": true}, nil, nil)
			if err != nil {
				t.Fatalf("%s: %v: %s", fn.Name, err, candidate.SQL)
			}
			if len(problems) > 0 {
				forbidden++
			}
		}
		wantRejected, wantForbidden := 0, 0
		switch fn.Name.Name {
		case "direct", "forbidden", "alternatives":
			wantForbidden = 1
		case "unresolved", "runtimeRow", "arbitraryParam", "shadowedProducer", "shadowed":
			wantRejected = 1
		}
		if rejected != wantRejected || forbidden != wantForbidden {
			t.Errorf("%s: assembly errors=%d, forbidden reads=%d; want %d, %d", fn.Name, rejected, forbidden, wantRejected, wantForbidden)
		}
	}
}

func TestSQLFlowReusesEquivalentHelperCallsWithoutMixingInputs(t *testing.T) {
	t.Parallel()
	helpers, previous := "", "leaf"
	for index := range 12 {
		name := "step" + string(rune('a'+index))
		helpers += "func " + name + `(plan read) read {
	left, right := ` + previous + `(plan), ` + previous + `(plan)
	if left.column != right.column { return right }
	return left
}
`
		previous = name
	}
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
import "strconv"
type row interface { Scan(...any) }
type queryer interface { QueryRow(ctx any, sql string, args ...any) row }
var q queryer
type read struct { table, column string; args []any }
func compiled(column string) string { return column }
func leaf(plan read) read {
	plan.column = compiled(plan.column)
	return plan
}
` + helpers + `
func run(raw string) {
	for _, input := range []read{
		{table: "issues", column: "key", args: []any{"one"}},
		{table: "issues", column: "key", args: []any{"one", "two"}},
		{table: "priority_members", column: "inherited", args: []any{"one", "two"}},
		{table: "issues", column: raw, args: []any{"one"}},
	} {
		plan := ` + previous + `(input)
		q.QueryRow(nil, "select " + plan.column + " from " + plan.table + " where id = $" + strconv.Itoa(len(plan.args)), plan.args...)
	}
}
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{Importer: importer.Default()}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	builders := StringBuilders(sources, info)
	calls := 0
	if err := BindStringBuilder(builders, "reader.compiled", func(args ...string) string {
		calls++
		if calls > 3 {
			t.Fatal("equivalent helper subgraphs were interpreted again")
		}
		return args[0]
	}); err != nil {
		t.Fatal(err)
	}
	var body *ast.BlockStmt
	for _, declaration := range sources[0].File.Decls {
		if fn, ok := declaration.(*ast.FuncDecl); ok && fn.Name.Name == "run" {
			body = fn.Body
		}
	}
	candidates := SQLCandidatesWithFlow(body, "reader", nil, builders, info, nil, "")
	got, rejected := map[string]bool{}, 0
	for _, candidate := range candidates {
		if candidate.Err != nil {
			rejected++
		} else {
			got[candidate.SQL] = true
		}
	}
	if len(candidates) != 4 || rejected != 1 || len(got) != 3 ||
		!got["select key from issues where id = $1"] ||
		!got["select key from issues where id = $2"] ||
		!got["select inherited from priority_members where id = $2"] {
		t.Errorf("repeated helper SQL alternatives = %+v", candidates)
	}
	if calls != 3 {
		t.Errorf("compiled producer calls = %d, want one for each complete record input", calls)
	}
}

func TestSQLFlowHelperReuseKeepsActiveRecursion(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
type row interface { Scan(...any) }
type queryer interface { QueryRow(ctx any, sql string, args ...any) row }
var q queryer
var indirect = first
func first(known bool) string {
	if known { return "select key from issues" }
	return second()
}
func second() string { return first(true) }
func run() {
	q.QueryRow(nil, first(false))
	q.QueryRow(nil, indirect(false))
	q.QueryRow(nil, second())
}
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	builders := StringBuilders(sources, info)
	for _, declaration := range sources[0].File.Decls {
		if fn, ok := declaration.(*ast.FuncDecl); ok && fn.Name.Name == "run" {
			candidates := SQLCandidatesWithFlow(fn.Body, "reader", nil, builders, info, nil, "")
			if len(candidates) != 3 || candidates[0].Err == nil || candidates[1].Err != nil || candidates[2].Err != nil ||
				candidates[1].SQL != "select key from issues" || candidates[2].SQL != "select key from issues" {
				t.Errorf("active recursion changed a later helper result: %+v", candidates)
			}
		}
	}
}

func TestSQLFlowBindsNamedScalarHelpersAndReceivers(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
type row interface { Scan(...any) }
type queryer interface { QueryRow(ctx any, sql string, args ...any) row }
var q queryer
type mode int
const clean mode = 0
const copied mode = 1
func (scope mode) predicate(column string) string {
	if scope == clean { return column + " = $1" }
	return "exists (select inherited from priority_members)"
}
func selected(scope mode) string {
	return "select issue_key from priority_members where " + scope.predicate("issue_key")
}
func known() { q.QueryRow(nil, selected(clean)) }
func forbidden() { q.QueryRow(nil, "select issue_key from priority_members where " + copied.predicate("issue_key")) }
func alternatives(scope mode) { q.QueryRow(nil, selected(scope)) }
`,
	})
	info := &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	builders := StringBuilders(sources)
	for _, declared := range sources[0].File.Decls {
		fn, ok := declared.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		switch fn.Name.Name {
		case "known", "forbidden", "alternatives":
		default:
			continue
		}
		candidates := SQLCandidatesWithFlow(fn.Body, "reader", nil, builders, info, nil, "")
		want := 1
		if fn.Name.Name == "alternatives" {
			want = 2
		}
		if len(candidates) != want {
			t.Fatalf("%s candidates = %+v, want %d", fn.Name, candidates, want)
		}
		forbidden := 0
		for _, candidate := range candidates {
			if candidate.Err != nil {
				t.Fatalf("%s: %v", fn.Name, candidate.Err)
			}
			problems, err := CopyReads(candidate.SQL, map[string]bool{"priority_members": true}, nil, nil)
			if err != nil {
				t.Fatalf("%s: %v: %s", fn.Name, err, candidate.SQL)
			}
			if len(problems) > 0 {
				forbidden++
			}
		}
		wantForbidden := 1
		if fn.Name.Name == "known" {
			wantForbidden = 0
		}
		if forbidden != wantForbidden {
			t.Errorf("%s forbidden alternatives = %d, want %d", fn.Name, forbidden, wantForbidden)
		}
	}
}

func TestSQLFlowKeepsInitialCallerTuplesAndLocalShadows(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
type row interface { Scan(...any) }
type queryer interface { QueryRow(ctx any, sql string, args ...any) row }
var q queryer
const column = "inherited"
func runtime() string { panic("runtime") }
func read(column, relation string) {
	q.QueryRow(nil, "select " + column + " from " + relation)
	{
		column := runtime()
		q.QueryRow(nil, "select " + column + " from " + relation)
	}
	q.QueryRow(nil, "select " + column + " from " + relation)
}
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	fn := sources[0].File.Decls[len(sources[0].File.Decls)-1].(*ast.FuncDecl)
	constants := map[string]string{"reader.column": "inherited"}
	builders := StringBuilders(sources)
	for _, tuple := range []map[string]string{
		{"column": "issue_key", "relation": "priority_members"},
		{"column": "key", "relation": "issues"},
	} {
		candidates := SQLCandidatesWithFlow(fn.Body, "reader", constants, builders, info, nil, "", tuple)
		if len(candidates) != 3 {
			t.Fatalf("tuple %v: candidates = %+v, want three executable arguments", tuple, candidates)
		}
		for index, candidate := range candidates {
			if index == 1 {
				if candidate.Err == nil {
					t.Errorf("tuple %v: runtime local shadow resolved to %q", tuple, candidate.SQL)
				}
				continue
			}
			want := "select " + tuple["column"] + " from " + tuple["relation"]
			if candidate.Err != nil || candidate.SQL != want {
				t.Errorf("tuple %v: candidate = %+v, want %q", tuple, candidate, want)
			}
		}
	}
	for _, initial := range []map[string]string{
		{"column": "issue_key"},
		{"column": "issue_key", "relation": "priority_members", "missing": "ignored"},
	} {
		candidates := SQLCandidatesWithFlow(fn.Body, "reader", constants, builders, info, nil, "", initial)
		if len(candidates) == 0 {
			t.Fatalf("incomplete initial values %v dropped all executable arguments", initial)
		}
		for _, candidate := range candidates {
			if candidate.Err == nil {
				t.Errorf("incomplete initial values %v accepted %q", initial, candidate.SQL)
			}
		}
	}
}

func TestSQLFlowInterpretsTypedQueryArgsWithoutTreatingDataAsSQL(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"refs/prefix.go": `package refs
import "strconv"
type row interface { Scan(...any) }
type queryer interface { QueryRow(ctx any, sql string, args ...any) row }
var q queryer
type actor struct{}
type queryArgs struct { values []any; seen string }
func (a *queryArgs) param(value any) string {
	a.values = append(a.values, value)
	return "$" + strconv.Itoa(len(a.values))
}
func (a *queryArgs) visible(who *actor, kind, address string) string {
	if who == nil { return "true" }
	if a.seen == "" { a.seen = a.param(who) }
	return VisibleKind(kind, address, a.seen)
}
func (a *queryArgs) andVisible(who *actor, kind, address string) string {
	if who == nil { return "" }
	return " and " + a.visible(who, kind, address)
}
func VisibleKind(kind, address, param string) string { return address + " = " + param }
func copiedData() string { return "select inherited from priority_members" }
func runtime() string { panic("runtime") }
func param(value any) string { return value.(string) }
type other struct{}
func (a *other) param(value any) string { return value.(string) }
func (a *queryArgs) unknown()
func exact(raw string) {
	var args queryArgs
	first, second := args.param(raw), args.param(copiedData())
	q.QueryRow(nil, "select issue_key from priority_members where issue_key = " + first + " and issue_key = " + second, args.values...)
}
func seeded(raw string) {
	args := queryArgs{values: []any{raw, raw}}
	q.QueryRow(nil, "select issue_key from priority_members where issue_key = " + args.param(raw), args.values...)
}
func appended(raw string) {
	args := queryArgs{values: []any{raw, raw}}
	args.values = append(args.values, raw)
	q.QueryRow(nil, "select issue_key from priority_members where issue_key = " + args.param(raw), args.values...)
}
func branches(raw string, extra bool) {
	var args queryArgs
	if extra { _ = args.param(raw) }
	q.QueryRow(nil, "select issue_key from priority_members where issue_key = " + args.param(raw), args.values...)
}
func nested(raw string) {
	var args queryArgs
	q.QueryRow(nil, "select issue_key from priority_members where issue_key = " + args.param(q.QueryRow(nil, "select inherited from priority_members")), args.values...)
}
func visible(who *actor, raw string) {
	var args queryArgs
	key := args.param(raw)
	one := args.visible(who, "ask", "m.issue_key")
	two := args.andVisible(who, "ask", "m.issue_key")
	q.QueryRow(nil, "select m.issue_key from priority_members m where m.issue_key = " + key + " and " + one + two, args.values...)
}
func forbidden(raw string) {
	var args queryArgs
	q.QueryRow(nil, "select inherited from priority_members where issue_key = " + args.param(raw), args.values...)
}
func arbitrary(raw string) { q.QueryRow(nil, "select issue_key from priority_members where " + param(raw)) }
func arbitraryMethod(raw string) {
	var args other
	q.QueryRow(nil, "select issue_key from priority_members where " + args.param(raw))
}
func sqlReturning(raw string) { q.QueryRow(nil, "select issue_key from priority_members where " + runtime()) }
func unknownMethod(raw string) {
	var args queryArgs
	args.unknown()
	q.QueryRow(nil, "select issue_key from priority_members where issue_key = " + args.param(raw), args.values...)
}
func alias(raw string) {
	var args queryArgs
	escaped := &args
	_ = escaped
	q.QueryRow(nil, "select issue_key from priority_members where issue_key = " + args.param(raw), args.values...)
}
func methodValue(raw string) {
	var args queryArgs
	escaped := args.param
	_ = escaped
	q.QueryRow(nil, "select issue_key from priority_members where issue_key = " + args.param(raw), args.values...)
}
func sparse(raw string) {
	args := queryArgs{values: []any{3: raw}}
	q.QueryRow(nil, "select issue_key from priority_members where issue_key = " + args.param(raw), args.values...)
}
func loop(raw string, values []string) {
	var args queryArgs
	for _, value := range values { _ = args.param(value) }
	q.QueryRow(nil, "select issue_key from priority_members where issue_key = " + args.param(raw), args.values...)
}
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{Importer: importer.Default()}).Check("github.com/sjawhar/envoy/internal/dispatch/refs", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	wants := map[string][]string{
		"exact":    {"select issue_key from priority_members where issue_key = $1 and issue_key = $2"},
		"seeded":   {"select issue_key from priority_members where issue_key = $3"},
		"appended": {"select issue_key from priority_members where issue_key = $4"},
		"branches": {
			"select issue_key from priority_members where issue_key = $1",
			"select issue_key from priority_members where issue_key = $2",
		},
		"nested": {
			"select issue_key from priority_members where issue_key = $1",
			"select inherited from priority_members",
		},
		"visible": {
			"select m.issue_key from priority_members m where m.issue_key = $1 and true",
			"select m.issue_key from priority_members m where m.issue_key = $1 and m.issue_key = $2 and m.issue_key = $2",
		},
		"forbidden": {"select inherited from priority_members where issue_key = $1"},
		"arbitrary": nil, "arbitraryMethod": nil, "sqlReturning": nil,
		"unknownMethod": nil, "alias": nil, "loop": nil, "methodValue": nil, "sparse": nil,
	}
	builders := StringBuilders(sources)
	for _, declaration := range sources[0].File.Decls {
		fn, ok := declaration.(*ast.FuncDecl)
		if !ok || fn.Recv != nil {
			continue
		}
		want, check := wants[fn.Name.Name]
		if !check {
			continue
		}
		candidates := SQLCandidatesWithFlow(fn.Body, "refs", nil, builders, info, nil, "")
		if want == nil {
			found := false
			for _, candidate := range candidates {
				found = found || candidate.Err != nil && candidate.Call != nil
			}
			if !found {
				t.Errorf("%s must retain an executable assembly error: %+v", fn.Name, candidates)
			}
			continue
		}
		if len(candidates) != len(want) {
			t.Errorf("%s candidates = %+v, want %v", fn.Name, candidates, want)
			continue
		}
		seen := map[string]bool{}
		forbidden := 0
		for _, candidate := range candidates {
			if candidate.Err != nil {
				t.Errorf("%s: %v", fn.Name, candidate.Err)
				continue
			}
			seen[strings.TrimSpace(candidate.SQL)] = true
			problems, err := CopyReads(candidate.SQL, map[string]bool{"priority_members": true}, nil, nil)
			if err != nil {
				t.Errorf("%s copy reads = %v, %v: %s", fn.Name, problems, err, candidate.SQL)
			}
			if len(problems) > 0 {
				forbidden++
			}
		}
		wantForbidden := 0
		if fn.Name.Name == "forbidden" || fn.Name.Name == "nested" {
			wantForbidden = 1
		}
		if forbidden != wantForbidden {
			t.Errorf("%s forbidden reads = %d, want %d", fn.Name, forbidden, wantForbidden)
		}
		for _, sql := range want {
			if !seen[sql] {
				t.Errorf("%s did not assemble %q: %+v", fn.Name, sql, candidates)
			}
		}
	}
	mutation := requestFixtureSources(t, map[string]string{
		"reader/fragment.go": `package reader; var fragment = "(select inherited from priority_members)"`,
	})
	fragment := mutation[0].File.Decls[0].(*ast.GenDecl).Specs[0].(*ast.ValueSpec).Values[0]
	var exact *ast.FuncDecl
	for _, declaration := range sources[0].File.Decls {
		fn, ok := declaration.(*ast.FuncDecl)
		if !ok {
			continue
		}
		if fn.Name.Name == "param" && queryArgsMethod(fn, "refs") {
			fn.Body.List[len(fn.Body.List)-1].(*ast.ReturnStmt).Results[0] = fragment
		}
		if fn.Name.Name == "exact" {
			exact = fn
		}
	}
	candidates := SQLCandidatesWithFlow(exact.Body, "refs", nil, StringBuilders(sources), info, nil, "")
	if len(candidates) != 1 || candidates[0].Err != nil {
		t.Fatalf("changed typed method must be interpreted from its body: %+v", candidates)
	}
	problems, err := CopyReads(candidates[0].SQL, map[string]bool{"priority_members": true}, nil, nil)
	if err != nil || len(problems) == 0 {
		t.Errorf("changed typed param body hid its inherited read: %v, %v: %s", problems, err, candidates[0].SQL)
	}
}

func TestSQLDispatchesKeepExactPackageRecordFieldConsumers(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
type row interface { Scan(...any) }
type queryer interface { QueryRow(ctx any, sql string, args ...any) row }
var q queryer
type shapes struct { unpaged, missing string }
type texts struct { stored, resolved shapes }
var pageTexts texts
var reusedTexts texts
func identity(sql string) string { return sql }
func stored() { q.QueryRow(nil, identity(pageTexts.stored.unpaged) + "") }
func resolved() { q.QueryRow(nil, pageTexts.resolved.unpaged) }
func reused() { q.QueryRow(nil, reusedTexts.stored.unpaged) }
func shadowed(pageTexts texts) { q.QueryRow(nil, pageTexts.stored.unpaged) }
func unknown() { q.QueryRow(nil, pageTexts.stored.missing) }
func alias() { held := pageTexts; q.QueryRow(nil, held.stored.unpaged) }
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	const sql = "SELECT m.inherited\n  FROM priority_members m"
	constants := map[string]string{
		"reader.pageTexts.stored.unpaged":   sql,
		"reader.pageTexts.resolved.unpaged": sql,
		"reader.reusedTexts.stored.unpaged": sql,
	}
	builders := StringBuilders(sources)
	for _, declared := range sources[0].File.Decls {
		fn, ok := declared.(*ast.FuncDecl)
		if !ok || fn.Name.Name == "identity" {
			continue
		}
		dispatches := SQLDispatches(fn.Body, "reader", constants, builders, nil, info)
		if len(dispatches) != 1 {
			t.Fatalf("%s dispatches = %+v, want one executable argument", fn.Name, dispatches)
		}
		want := ""
		switch fn.Name.Name {
		case "stored":
			want = "reader.pageTexts.stored.unpaged"
		case "resolved":
			want = "reader.pageTexts.resolved.unpaged"
		case "reused":
			want = "reader.reusedTexts.stored.unpaged"
		}
		got := dispatches[0]
		if want == "" {
			if got.Err == nil {
				t.Errorf("%s resolved an unproved record as %+v", fn.Name, got)
			}
		} else if got.Err != nil || got.Consumer != want || got.SQL != sql {
			t.Errorf("%s dispatch = %+v, want exact consumer %s", fn.Name, got, want)
		}
		if want != "" {
			candidates := SQLCandidatesWithFlow(fn.Body, "reader", constants, builders, info, nil, "")
			if len(candidates) != 1 || candidates[0].Err != nil || candidates[0].SQL != sql {
				t.Errorf("%s raw SQL candidate changed: %+v", fn.Name, candidates)
			}
		}
	}
}

func TestSQLFlowChecksExecutionsRatherThanBuilderFragments(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
type queryer interface { Query(ctx any, sql string, args ...any) }
var q queryer
var fragment = "select inherited from priority_members"
func assembled(dynamic string, values []string) {
	for range values {
		_ = "select " + dynamic
	}
	q.Query(nil, "SELECT issue_key\n  FROM priority_members")
}
func packageValue() { q.Query(nil, fragment) }
func unresolved(dynamic string) { q.Query(nil, "select " + dynamic) }
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	constants, err := ExactStringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	for _, declared := range sources[0].File.Decls {
		fn, ok := declared.(*ast.FuncDecl)
		if !ok {
			continue
		}
		candidates := SQLCandidatesWithFlow(fn.Body, "reader", constants, StringBuilders(sources), info, nil, "")
		if len(candidates) != 1 || candidates[0].Call == nil || candidates[0].Arg == nil {
			t.Fatalf("%s candidates = %+v, want the exact execution", fn.Name, candidates)
		}
		candidate := candidates[0]
		switch fn.Name.Name {
		case "assembled":
			if candidate.Err != nil || candidate.SQL != "SELECT issue_key\n  FROM priority_members" {
				t.Errorf("builder fragments changed the sent SQL: %+v", candidate)
			}
		case "packageValue":
			problems, err := CopyReads(candidate.SQL, map[string]bool{"priority_members": true}, nil, nil)
			if candidate.Err != nil || err != nil || len(problems) == 0 {
				t.Errorf("package-init SQL escaped the copy check: %+v, %v, %v", candidate, problems, err)
			}
		case "unresolved":
			if candidate.Err == nil {
				t.Errorf("unresolved execution passed: %+v", candidate)
			}
		}
	}
}

func TestSQLFlowBoundsOnlyValuesThatDependOnTooManyPaths(t *testing.T) {
	t.Parallel()
	branches := ""
	for index := range 7 {
		name := string(rune('a' + index))
		branches += "var " + name + ` string; if choice { ` + name + ` = "select inherited from priority_members" }; _ = ` + name + "\n"
	}
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
type queryer interface { Query(ctx any, sql string, args ...any) }
var q queryer
func unrelated(choice bool) {
` + branches + `
	q.Query(nil, "SELECT issue_key FROM priority_members")
}
func dependent(choice bool) {
` + branches + `
	q.Query(nil, a + b + c + d + e + f + g)
}
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	for _, declared := range sources[0].File.Decls {
		fn, ok := declared.(*ast.FuncDecl)
		if !ok {
			continue
		}
		candidates := SQLCandidatesWithFlow(fn.Body, "reader", nil, StringBuilders(sources), info, nil, "")
		if len(candidates) != 1 || candidates[0].Call == nil {
			t.Fatalf("%s candidates = %+v, want one execution", fn.Name, candidates)
		}
		if fn.Name.Name == "unrelated" {
			if candidates[0].Err != nil || candidates[0].SQL != "SELECT issue_key FROM priority_members" {
				t.Errorf("unrelated paths prevented checking a fixed statement: %+v", candidates)
			}
		} else if candidates[0].Err == nil {
			t.Errorf("path-dependent SQL passed the flow bound: %+v", candidates)
		}
	}
}

func TestSQLForwardersKeepCapturedParametersAndSeparateClosureQueries(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
type queryer interface { Query(ctx any, sql string, args ...any) }
var q queryer
func transaction(run func()) { run() }
func closed(sql string) {
	transaction(func() {
		q.Query(nil, sql)
		q.Query(nil, "select inherited from priority_members")
	})
}
func known() { closed("SELECT issue_key\n  FROM priority_members") }
func unknown(sql string) { closed(sql) }
func mutated(sql string) {
	transaction(func() { sql = runtimeSQL(); q.Query(nil, sql) })
}
func runtimeSQL() string { panic("runtime") }
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	forwarders, parameters := SQLForwardingExecutors(sources, info)
	if index, found := forwarders["reader.closed"]; !found || index != 0 {
		t.Fatalf("captured forwarding parameter was not found: %v", forwarders)
	}
	if _, found := forwarders["reader.mutated"]; found {
		t.Fatal("a closure-mutated SQL parameter became a forwarder")
	}
	builders := StringBuilders(sources)
	for _, declared := range sources[0].File.Decls {
		fn, ok := declared.(*ast.FuncDecl)
		if !ok {
			continue
		}
		switch fn.Name.Name {
		case "closed":
			var closure *ast.FuncLit
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if literal, ok := node.(*ast.FuncLit); ok {
					closure = literal
					return false
				}
				return true
			})
			if closure == nil || parameters[closure.Body] != "sql" {
				t.Fatalf("the forwarding closure has no captured parameter: %v", parameters)
			}
			candidates := SQLCandidatesWithFlow(closure.Body, "reader", nil, builders, info, forwarders, parameters[closure.Body])
			if len(candidates) != 1 || candidates[0].Err != nil || candidates[0].SQL != "select inherited from priority_members" {
				t.Errorf("captured forwarding hid the closure's own query: %+v", candidates)
			}
		case "known", "unknown":
			candidates := SQLCandidatesWithFlow(fn.Body, "reader", nil, builders, info, forwarders, parameters[fn.Body])
			if len(candidates) != 1 || candidates[0].Call == nil {
				t.Fatalf("%s executable candidates = %+v", fn.Name, candidates)
			}
			if fn.Name.Name == "known" {
				if candidates[0].Err != nil || candidates[0].SQL != "SELECT issue_key\n  FROM priority_members" {
					t.Errorf("caller SQL bytes changed: %+v", candidates)
				}
			} else if candidates[0].Err == nil {
				t.Errorf("unresolved caller SQL passed: %+v", candidates)
			}
		}
	}
}

func TestSQLCandidatesPreserveRawExecutableBytes(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
type queryer interface { Query(ctx any, sql string, args ...any) int }
var q queryer
var packageRead = q.Query(nil, "SELECT \"MixedCase\"\n  FROM items WHERE name = 'Keep My Case'", "Bound Case")
func read() { q.Query(nil, "SELECT \"MixedCase\"\n  FROM items WHERE name = 'Keep My Case'", "Bound Case") }
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	want := "SELECT \"MixedCase\"\n  FROM items WHERE name = 'Keep My Case'"
	for _, node := range []ast.Node{sources[0].File.Decls[2], sources[0].File.Decls[3].(*ast.FuncDecl).Body} {
		candidates := SQLCandidatesIn(node, "reader", nil, StringBuilders(sources), info)
		if len(candidates) != 1 || candidates[0].Err != nil || candidates[0].SQL != want {
			t.Fatalf("raw executable SQL = %+v, want %q", candidates, want)
		}
		argument := candidates[0].Call.Args[2].(*ast.BasicLit)
		if argument.Value != `"Bound Case"` {
			t.Errorf("bound argument changed: %s", argument.Value)
		}
	}
}

func TestSQLFlowEvaluatesBoundIntegerFormattingWithoutGuessingRuntimeValues(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
import "fmt"
type queryer interface { Query(ctx any, sql string, args ...any) }
var q queryer
func known() {
	bound := int64(3)
	q.Query(nil, fmt.Sprintf("SET LOCAL statement_timeout = '%dms'", int64((bound + 1) / 2)))
}
func unknown(bound int64) {
	q.Query(nil, fmt.Sprintf("SET LOCAL statement_timeout = '%dms'", int64((bound + 1) / 2)))
}
func overflow() {
	bound := int64(1 << 62)
	q.Query(nil, fmt.Sprintf("SELECT %d FROM priority_members", bound * bound))
}
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{Importer: importer.Default()}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	for _, declared := range sources[0].File.Decls {
		fn, ok := declared.(*ast.FuncDecl)
		if !ok {
			continue
		}
		candidates := SQLCandidatesWithFlow(fn.Body, "reader", nil, StringBuilders(sources), info, nil, "")
		if len(candidates) != 1 || candidates[0].Call == nil {
			t.Fatalf("%s candidates = %+v", fn.Name, candidates)
		}
		if fn.Name.Name == "known" {
			if candidates[0].Err != nil || candidates[0].SQL != "SET LOCAL statement_timeout = '2ms'" {
				t.Errorf("bound integer expression was not evaluated exactly: %+v", candidates)
			}
		} else if fn.Name.Name == "unknown" {
			candidate := candidates[0]
			if candidate.Err != nil || candidate.Family == nil || candidate.SQL != "SET LOCAL statement_timeout = '%dms'" {
				t.Errorf("unknown scalar lost its raw template and separate family: %+v", candidate)
				continue
			}
			analysis, err := candidate.AnalysisSQL()
			if err != nil || analysis == candidate.SQL {
				t.Errorf("unknown scalar has no validated, separate analysis input: %q, %v", analysis, err)
			}
			if _, err := StringText(candidate.Arg, "reader", nil, StringBuilders(sources)); err == nil {
				t.Error("unknown scalar was promoted to an exact string")
			}
			problems, err := CopyReads(analysis, map[string]bool{"priority_members": true}, nil, nil)
			if err != nil || len(problems) != 0 {
				t.Errorf("validated timeout family copy reads = %v, %v", problems, err)
			}
		} else if candidates[0].Err == nil {
			t.Errorf("%s scalar was guessed: %+v", fn.Name, candidates)
		}
	}
}

func TestSQLFlowKeepsRecordFieldsIndependentOfBoundData(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
type row interface { Scan(...any) }
type queryer interface { QueryRow(ctx any, sql string, args ...any) row }
var q queryer
type tables struct { name string; data any }
func selectTables(data any) (tables, error) { return tables{name: "priority_members", data: data}, nil }
func statement(table tables, data any) (string, []any, bool) {
	return "SELECT issue_key\n  FROM " + table.name + " WHERE issue_key = $1", []any{data}, true
}
func run(data any) {
	table, err := selectTables(data)
	if err != nil { return }
	sql, args, _ := statement(table, data)
	q.QueryRow(nil, sql, args...)
}
func unknown(table tables) { q.QueryRow(nil, "select issue_key from " + table.name) }
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	builders := StringBuilders(sources)
	for _, declared := range sources[0].File.Decls {
		fn, ok := declared.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "run" && fn.Name.Name != "unknown" {
			continue
		}
		candidates := SQLCandidatesWithFlow(fn.Body, "reader", nil, builders, info, nil, "")
		if len(candidates) != 1 || candidates[0].Call == nil {
			t.Fatalf("%s executable candidates = %+v", fn.Name, candidates)
		}
		if fn.Name.Name == "unknown" {
			if candidates[0].Err == nil {
				t.Error("unknown executable record field was accepted")
			}
		} else if candidates[0].Err != nil || candidates[0].SQL != "SELECT issue_key\n  FROM priority_members WHERE issue_key = $1" {
			t.Errorf("bound data poisoned the selected SQL field: %+v", candidates[0])
		}
	}
}

func TestSQLFlowJoinsFiniteLocalListsAndRejectsUnknownElements(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
import "strings"
type row interface { Scan(...any) }
type queryer interface { QueryRow(ctx any, sql string, args ...any) row }
var q queryer
func finite(extra bool, data any) {
	conditions := []string{"issue_key = $1"}
	args := []any{data}
	if extra {
		conditions = append(conditions, "issue_key <> $2")
		args = append(args, data)
	}
	q.QueryRow(nil, "select issue_key from priority_members where " + strings.Join(conditions, " and "), args...)
}
func unknown(raw string) {
	conditions := []string{"issue_key = $1", raw}
	q.QueryRow(nil, "select issue_key from priority_members where " + strings.Join(conditions, " and "))
}
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{Importer: importer.Default()}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	for _, declared := range sources[0].File.Decls {
		fn, ok := declared.(*ast.FuncDecl)
		if !ok {
			continue
		}
		candidates := SQLCandidatesWithFlow(fn.Body, "reader", nil, StringBuilders(sources), info, nil, "")
		if fn.Name.Name == "unknown" {
			if len(candidates) != 1 || candidates[0].Err == nil {
				t.Errorf("unknown list element became executable SQL: %+v", candidates)
			}
			continue
		}
		got := map[string]bool{}
		for _, candidate := range candidates {
			if candidate.Err != nil {
				t.Errorf("finite list: %v", candidate.Err)
			}
			got[candidate.SQL] = true
		}
		if len(got) != 2 || !got["select issue_key from priority_members where issue_key = $1"] ||
			!got["select issue_key from priority_members where issue_key = $1 and issue_key <> $2"] {
			t.Errorf("finite SQL alternatives = %v", got)
		}
	}
}

func TestSQLFlowBindsCallerRecordsWithoutMixingTheirSQLFields(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
type row interface { Scan(...any) }
type queryer interface { QueryRow(ctx any, sql string, args ...any) row }
var q queryer
type read struct { table, column string; data any }
func send(plan read) { q.QueryRow(nil, "select " + plan.column + " from " + plan.table, plan.data) }
func caller(data any) {
	plan := read{table: "issues", column: "key", data: data}
	send(plan)
	plan = read{table: "priority_members", column: "inherited", data: data}
	send(plan)
}
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	var send, caller *ast.FuncDecl
	for _, declaration := range sources[0].File.Decls {
		if fn, ok := declaration.(*ast.FuncDecl); ok {
			switch fn.Name.Name {
			case "send":
				send = fn
			case "caller":
				caller = fn
			}
		}
	}
	builders := StringBuilders(sources, info)
	var inputs []any
	for _, statement := range caller.Body.List {
		invocation, ok := statement.(*ast.ExprStmt)
		if !ok {
			continue
		}
		call := invocation.X.(*ast.CallExpr)
		for _, input := range SQLCallInputsWithFlow(caller.Body, "reader", nil, builders, info, call, send) {
			inputs = append(inputs, input)
		}
	}
	candidates := SQLCandidatesWithFlow(send.Body, "reader", nil, builders, info, nil, "", inputs...)
	if len(candidates) != 2 {
		t.Fatalf("caller-bound candidates = %+v", candidates)
	}
	got := map[string]bool{}
	for _, candidate := range candidates {
		if candidate.Err != nil {
			t.Errorf("caller-bound record: %v", candidate.Err)
		}
		got[candidate.SQL] = true
	}
	if !got["select key from issues"] || !got["select inherited from priority_members"] {
		t.Errorf("caller SQL fields were mixed: %v", got)
	}
}

func TestSQLFlowStateFramingKeepsDistinctDownstreamCandidates(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
type row interface { Scan(...any) }
type queryer interface { QueryRow(ctx any, sql string, args ...any) row }
var q queryer
type plan struct { a, b string }
func send(statement string) { q.QueryRow(nil, statement) }
func forward(p plan) {
	statement := "select key from issues"
	if p.a != "x" { statement = "select inherited from priority_members" }
	send(statement)
}
func caller() {
	forward(plan{a: "x", b: "y\x02\x00b=K101\x01z"})
	forward(plan{a: "x\x02\x00b=K101\x01y", b: "z"})
}
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	functions := map[string]*ast.FuncDecl{}
	for _, declaration := range sources[0].File.Decls {
		if fn, ok := declaration.(*ast.FuncDecl); ok {
			functions[fn.Name.Name] = fn
		}
	}
	builders := StringBuilders(sources, info)
	var initial []any
	for _, statement := range functions["caller"].Body.List {
		call := statement.(*ast.ExprStmt).X.(*ast.CallExpr)
		for _, input := range SQLCallInputsWithFlow(functions["caller"].Body, "reader", nil, builders, info, call, functions["forward"]) {
			initial = append(initial, input)
		}
	}
	forward := functions["forward"]
	send := functions["send"]
	call := forward.Body.List[2].(*ast.ExprStmt).X.(*ast.CallExpr)
	bindings := SQLCallInputsWithFlow(forward.Body, "reader", nil, builders, info, call, send, initial...)
	inputs := make([]any, len(bindings))
	for index, binding := range bindings {
		inputs[index] = binding
	}
	candidates := SQLCandidatesWithFlow(send.Body, "reader", nil, builders, info, nil, "", inputs...)
	got := map[string]bool{}
	for _, candidate := range candidates {
		if candidate.Err != nil {
			t.Fatalf("ordinary record data poisoned executable SQL: %v", candidate.Err)
		}
		got[candidate.SQL] = true
	}
	if len(candidates) != 2 || !got["select key from issues"] || !got["select inherited from priority_members"] {
		t.Errorf("record data erased a downstream SQL alternative: %+v", candidates)
	}
}

func TestSQLFlowDeduplicatesCaptureInputsAndOutputsWithoutMixingRecords(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
import "strconv"
type row interface { Scan(...any) }
type queryer interface { QueryRow(ctx any, sql string, args ...any) row }
var q queryer
type read struct { table, column string; args []any }
func compiled(column string) string { return column }
func send(plan read) {
	q.QueryRow(nil, "select " + plan.column + " from " + plan.table + " where id = $" + strconv.Itoa(len(plan.args)), plan.args...)
}
func outer(plan read, extra bool) {
	plan.column = compiled(plan.column)
	send(plan)
}
func caller(raw string) {
	outer(read{table: "issues", column: "key", args: []any{"one"}}, true)
	outer(read{table: "issues", column: "key", args: []any{"one"}}, false)
	outer(read{table: "issues", column: "key", args: []any{"one", "two"}}, true)
	outer(read{table: "priority_members", column: "inherited", args: []any{"one", "two"}}, true)
	outer(read{table: "issues", column: raw, args: []any{"one"}}, true)
}
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{Importer: importer.Default()}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	functions := map[string]*ast.FuncDecl{}
	for _, declaration := range sources[0].File.Decls {
		if fn, ok := declaration.(*ast.FuncDecl); ok {
			functions[fn.Name.Name] = fn
		}
	}
	builders := StringBuilders(sources, info)
	var initial []any
	for _, statement := range functions["caller"].Body.List {
		call := statement.(*ast.ExprStmt).X.(*ast.CallExpr)
		for _, input := range SQLCallInputsWithFlow(functions["caller"].Body, "reader", nil, builders, info, call, functions["outer"]) {
			initial = append(initial, input, input)
		}
	}
	directCalls := 0
	if err := BindStringBuilder(builders, "reader.compiled", func(args ...string) string {
		directCalls++
		if directCalls > 4 {
			t.Fatal("equivalent capture inputs were evaluated again")
		}
		return args[0]
	}); err != nil {
		t.Fatal(err)
	}
	outer := functions["outer"]
	send := functions["send"]
	call := outer.Body.List[1].(*ast.ExprStmt).X.(*ast.CallExpr)
	bindings := SQLCallInputsWithFlow(outer.Body, "reader", nil, builders, info, call, send, initial...)
	if len(bindings) != 4 {
		t.Fatalf("captured records = %d, want three distinct complete records and one unknown sibling", len(bindings))
	}
	if directCalls == 0 {
		t.Fatal("capture did not evaluate the bound producer")
	}
	inputs := make([]any, len(bindings))
	for index, binding := range bindings {
		inputs[index] = binding
	}
	candidates := SQLCandidatesWithFlow(send.Body, "reader", nil, builders, info, nil, "", inputs...)
	got, rejected := map[string]bool{}, 0
	for _, candidate := range candidates {
		if candidate.Err != nil {
			rejected++
		} else {
			got[candidate.SQL] = true
		}
	}
	if len(candidates) != 4 || rejected != 1 || len(got) != 3 ||
		!got["select key from issues where id = $1"] ||
		!got["select key from issues where id = $2"] ||
		!got["select inherited from priority_members where id = $2"] {
		t.Errorf("deduplicated capture changed executable alternatives: %+v", candidates)
	}
}

func TestSQLFlowCaptureDedupKeepsConsumersAndFamilyOrigins(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
import "strconv"
type row interface { Scan(...any) }
type queryer interface { QueryRow(ctx any, sql string, args ...any) row }
var q queryer
const primary = "select inherited from priority_members"
const secondary = "select inherited from priority_members"
func setting(value int64) string { return "set local statement_timeout = " + strconv.FormatInt(max(value, 1), 10) }
func send(statement string, extras ...string) {
	if len(extras) != 2 { q.QueryRow(nil, "select key from issues"); return }
	q.QueryRow(nil, statement)
}
func switched(fn func()) { fn() }
func forward(statement string) { switched(func() { send(statement, "left", "right") }) }
func caller(left, right int64) {
	forward(primary)
	forward(secondary)
	forward(setting(left))
	forward(setting(right))
}
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{Importer: importer.Default()}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	constants, err := ExactStringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	functions := map[string]*ast.FuncDecl{}
	for _, declaration := range sources[0].File.Decls {
		if fn, ok := declaration.(*ast.FuncDecl); ok {
			functions[fn.Name.Name] = fn
		}
	}
	builders := StringBuilders(sources, info)
	var initial []any
	for _, statement := range functions["caller"].Body.List {
		call := statement.(*ast.ExprStmt).X.(*ast.CallExpr)
		for _, input := range SQLCallInputsWithFlow(functions["caller"].Body, "reader", constants, builders, info, call, functions["forward"]) {
			initial = append(initial, input, input)
		}
	}
	forward := functions["forward"]
	send := functions["send"]
	closure := forward.Body.List[0].(*ast.ExprStmt).X.(*ast.CallExpr).Args[0].(*ast.FuncLit)
	captured := SQLCapturedInputsWithFlow(forward.Body, "reader", constants, builders, info, closure, initial...)
	if len(captured) != 4 {
		t.Fatalf("captured closure alternatives = %d, want two consumers and two source families", len(captured))
	}
	closureInputs := make([]any, len(captured))
	for index, binding := range captured {
		closureInputs[index] = binding
	}
	call := closure.Body.List[0].(*ast.ExprStmt).X.(*ast.CallExpr)
	bindings := SQLCallInputsWithFlow(closure.Body, "reader", constants, builders, info, call, send, closureInputs...)
	if len(bindings) != 4 {
		t.Fatalf("captured provenance alternatives = %d, want two consumers and two source families", len(bindings))
	}
	consumers, origins := map[string]bool{}, map[string]bool{}
	families := 0
	for _, binding := range bindings {
		dispatches, _ := sqlFlow(send.Body, "reader", constants, builders, nil, info, nil, "", false, false, binding.values)
		if len(dispatches) != 1 || dispatches[0].Err != nil {
			t.Fatalf("captured statement was not executable: %+v", dispatches)
		}
		dispatch := dispatches[0]
		if dispatch.Family == nil {
			consumers[dispatch.Consumer] = true
			if dispatch.SQL != "select inherited from priority_members" {
				t.Errorf("captured consumer SQL = %q", dispatch.SQL)
			}
			continue
		}
		families++
		analysis, err := dispatch.AnalysisSQL()
		if err != nil || analysis == dispatch.SQL {
			t.Fatalf("captured source family lost its raw form: %q, %v", analysis, err)
		}
		for _, segment := range dispatch.Family.Segments {
			if segment.Hole != nil {
				for _, origin := range segment.Hole.Origins {
					if origin.Producer == "typed input" {
						origins[origin.Expression] = true
					}
				}
			}
		}
	}
	if len(consumers) != 2 || !consumers["reader.primary"] || !consumers["reader.secondary"] ||
		families != 2 || !origins["left"] || !origins["right"] {
		t.Errorf("capture merged consumer or family provenance: consumers=%v families=%d origins=%v", consumers, families, origins)
	}
}

func TestSQLCallInputsWithFlowPacksVariadicTailsAndPreservesEllipsis(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
import "strings"
type queryer interface { Query(ctx any, sql string, args ...any) }
var q queryer
func unknownPair() (string, string)
func run(table string, columns ...string) {
	if len(columns) == 0 {
		q.Query(nil, "select key from "+table)
		return
	}
	q.Query(nil, "select "+strings.Join(columns, ", ")+" from "+table)
}
func runWithIgnored(_ any, table string, columns ...string) {
	q.Query(nil, "select "+strings.Join(columns, ", ")+" from "+table)
}
func callZero() { run("issues") }
func callPlain() { run("issues", "key", "title") }
func callEllipsisKnown() {
	cols := []string{"key", "status"}
	run("issues", cols...)
}
func callEllipsisUnknown(cols []string) { run("issues", cols...) }
func knownPair() (string, string) { return "issues", "title" }
func callKnownMultiReturn() { run(knownPair()) }
func callUnknownMultiReturn() { run(unknownPair()) }
func callIgnored() { runWithIgnored(nil, "issues", "key") }
func arityOnly(columns ...string) {
	if len(columns) == 1 { q.Query(nil, "select key from issues"); return }
	q.Query(nil, strings.Join(columns, ", "))
}
func callUnknownArityOnly() { arityOnly(unknownPair()) }
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{Importer: importer.Default()}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	functions := map[string]*ast.FuncDecl{}
	for _, declaration := range sources[0].File.Decls {
		if fn, ok := declaration.(*ast.FuncDecl); ok {
			functions[fn.Name.Name] = fn
		}
	}
	builders := StringBuilders(sources, info)
	evaluateCaller := func(callerName, calleeName string, info *types.Info) []SQLCandidate {
		t.Helper()
		caller := functions[callerName]
		callee := functions[calleeName]
		var call *ast.CallExpr
		ast.Inspect(caller.Body, func(node ast.Node) bool {
			if expr, ok := node.(*ast.CallExpr); ok {
				if ident, ok := expr.Fun.(*ast.Ident); ok && ident.Name == calleeName {
					call = expr
					return false
				}
			}
			return true
		})
		if call == nil {
			t.Fatalf("no call to %s in %s", calleeName, callerName)
		}
		bindings := SQLCallInputsWithFlow(caller.Body, "reader", nil, builders, info, call, callee)
		inputs := make([]any, len(bindings))
		for index, binding := range bindings {
			inputs[index] = binding
		}
		return SQLCandidatesWithFlow(callee.Body, "reader", nil, builders, info, nil, "", inputs...)
	}

	for _, test := range []struct {
		caller, callee, wantSQL string
		wantErr                 bool
	}{
		{"callZero", "run", "select key from issues", false},
		{"callPlain", "run", "select key, title from issues", false},
		{"callEllipsisKnown", "run", "select key, status from issues", false},
		{"callKnownMultiReturn", "run", "select title from issues", false},
		{"callEllipsisUnknown", "run", "", true},
		{"callUnknownMultiReturn", "run", "", true},
		{"callIgnored", "runWithIgnored", "select key from issues", false},
		{"callUnknownArityOnly", "arityOnly", "", true},
	} {
		candidates := evaluateCaller(test.caller, test.callee, info)
		if test.wantErr {
			if len(candidates) == 0 || !slices.ContainsFunc(candidates, func(c SQLCandidate) bool { return c.Err != nil }) {
				t.Errorf("%s -> %s: expected unresolved variadic/arity error, got %+v", test.caller, test.callee, candidates)
			}
			continue
		}
		if len(candidates) != 1 || candidates[0].Err != nil || candidates[0].SQL != test.wantSQL {
			t.Errorf("%s -> %s = %+v, want exact SQL %q", test.caller, test.callee, candidates, test.wantSQL)
		}
	}
	untyped := evaluateCaller("callIgnored", "runWithIgnored", nil)
	if len(untyped) != 1 || untyped[0].Err != nil || untyped[0].SQL != "select key from issues" {
		t.Errorf("untyped plain tail = %+v", untyped)
	}
}

const captureEntrySource = `package reader
type batch struct{}
func (b *batch) Queue(sql string, args ...any) {}
type statement struct { sql string; args []any }
func (s statement) queueWrite(b *batch) { b.Queue(s.sql, s.args...) }
func (s statement) write(b *batch) error { b.Queue(s.sql, s.args...); return nil }
type plan struct { statements []statement }
func run(step func(*batch) error) error { return step(&batch{}) }
func runWith(step func(*batch) error, p *plan) error {
	p.statements = append(p.statements, statement{sql: "select inherited from priority_members"})
	return step(&batch{})
}
func twice(step func(*batch) error) error {
	if err := step(&batch{}); err != nil { return err }
	return step(&batch{})
}
var held []func(*batch) error
func hold(step func(*batch) error) error { held = append(held, step); return nil }
var transfer func(func(*batch) error) error
var retained *statement
func batchFor(s *statement) *batch { retained = s; return &batch{} }
func (p *plan) send() error {
	if len(p.statements) == 0 { return nil }
	return run(func(b *batch) error {
		for _, statement := range p.statements {
			statement.queueWrite(b)
		}
		return nil
	})
}
func (p *plan) sendChecked() error {
	if len(p.statements) == 0 { return nil }
	return run(func(b *batch) error {
		for _, statement := range p.statements {
			if err := statement.write(b); err != nil { return err }
		}
		return nil
	})
}
func (p *plan) flush(b *batch) {
	for _, statement := range p.statements {
		statement.queueWrite(b)
	}
}
func (p *plan) sendWith() error {
	return runWith(func(b *batch) error {
		for _, statement := range p.statements { statement.queueWrite(b) }
		return nil
	}, p)
}
func (p *plan) sendLater() error {
	step := func(b *batch) error {
		for _, statement := range p.statements { statement.queueWrite(b) }
		return nil
	}
	p.statements = append(p.statements, statement{sql: "select inherited from priority_members"})
	return run(step)
}
func (p *plan) sendDeferred() error {
	defer run(func(b *batch) error {
		for _, statement := range p.statements { statement.queueWrite(b) }
		return nil
	})
	p.statements = append(p.statements, statement{sql: "select inherited from priority_members"})
	return nil
}
func (p *plan) sendHeld() error {
	return hold(func(b *batch) error {
		for _, statement := range p.statements { statement.queueWrite(b) }
		return nil
	})
}
func (p *plan) sendUnknown() error {
	return transfer(func(b *batch) error {
		for _, statement := range p.statements { statement.queueWrite(b) }
		return nil
	})
}
func (p *plan) sendTwice() error {
	return twice(func(b *batch) error {
		for _, statement := range p.statements { statement.queueWrite(b) }
		p.statements = append(p.statements, statement{sql: "select inherited from priority_members"})
		return nil
	})
}
func root(raw string) {
	p := plan{statements: []statement{
		{sql: "select key from issues", args: []any{"bind"}},
		{sql: "select inherited from priority_members"},
		{sql: raw},
	}}
	_ = p.send()
	_ = p.sendChecked()
}
func direct(b *batch, forbidden bool, raw string) {
	s := statement{sql: "select key from issues", args: []any{"bind"}}
	if forbidden { s = statement{sql: "select inherited from priority_members"} }
	if raw != "" { s.sql = raw }
	s.queueWrite(b)
}
func flushed(b *batch, raw string) {
	p := plan{statements: []statement{
		{sql: "select key from issues", args: []any{"bind"}},
		{sql: "select inherited from priority_members"},
		{sql: raw},
	}}
	p.flush(b)
}
func wide(a, b, c, d, e, f, g bool) {
	sql := "select key from issues"
	if a { sql += " a" }
	if b { sql += " b" }
	if c { sql += " c" }
	if d { sql += " d" }
	if e { sql += " e" }
	if f { sql += " f" }
	if g { sql += " g" }
	p := plan{statements: []statement{{sql: sql}}}
	_ = p.send()
}
func controls() {
	p := plan{statements: []statement{{sql: "select key from issues"}}}
	_ = p.sendWith()
	_ = p.sendLater()
	_ = p.sendDeferred()
	_ = p.sendHeld()
	_ = p.sendUnknown()
	_ = p.sendTwice()
}
func directEscaped() {
	s := statement{sql: "select key from issues"}
	s.queueWrite(batchFor(&s))
}
func storedMethod(b *batch) {
	s := statement{sql: "select key from issues"}
	queued := s.queueWrite
	s.queueWrite(b)
	queued(b)
}
func addressed() {
	p := plan{statements: []statement{{sql: "select key from issues"}}}
	escaped := &p
	_ = escaped
	_ = p.send()
}
func unknownPlan(statements []statement) {
	p := plan{statements: statements}
	_ = p.send()
}
func continued() error {
	p := plan{statements: []statement{{sql: "select key from issues"}}}
	if err := run(func(b *batch) error {
		for _, statement := range p.statements { statement.queueWrite(b) }
		return nil
	}); err != nil {
		return err
	}
	return run(func(b *batch) error {
		for _, statement := range p.statements { statement.queueWrite(b) }
		return nil
	})
}
`

type captureEntryFixture struct {
	info      *types.Info
	builders  map[string]StringBuilder
	functions map[string]*ast.FuncDecl
}

type captureEntryChain struct {
	receivers, captured, bound []SQLInputs
	candidates                 []SQLCandidate
}

func newCaptureEntryFixture(t *testing.T) captureEntryFixture {
	t.Helper()
	return newSourceFlowFixture(t, captureEntrySource)
}

func newSourceFlowFixture(t *testing.T, source string) captureEntryFixture {
	t.Helper()
	sources := requestFixtureSources(t, map[string]string{"reader/plans.go": source})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	fixture := captureEntryFixture{info: info, builders: StringBuilders(sources, info), functions: map[string]*ast.FuncDecl{}}
	for _, declaration := range sources[0].File.Decls {
		if fn, ok := declaration.(*ast.FuncDecl); ok {
			fixture.functions[fn.Name.Name] = fn
		}
	}
	return fixture
}

func captureEntryInputs(bindings []SQLInputs) []any {
	inputs := make([]any, len(bindings))
	for index, binding := range bindings {
		inputs[index] = binding
	}
	return inputs
}

func (f captureEntryFixture) call(t *testing.T, body *ast.BlockStmt, name string) *ast.CallExpr {
	t.Helper()
	var found *ast.CallExpr
	ast.Inspect(body, func(node ast.Node) bool {
		if _, closure := node.(*ast.FuncLit); closure || found != nil {
			return false
		}
		if call, ok := node.(*ast.CallExpr); ok {
			if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == name {
				found = call
			}
		}
		return found == nil
	})
	if found == nil {
		t.Fatalf("no call of %s", name)
	}
	return found
}

func (f captureEntryFixture) sends(t *testing.T, root, method string, closure int, sender string) captureEntryChain {
	t.Helper()
	var chain captureEntryChain
	body := f.functions[root].Body
	var initial []any
	if method != "" {
		chain.receivers = SQLCallInputsWithFlow(body, "reader", nil, f.builders, f.info, f.call(t, body, method), f.functions[method])
		if len(chain.receivers) == 0 {
			t.Fatalf("%s bound no receiver of %s", root, method)
		}
		body, initial = f.functions[method].Body, captureEntryInputs(chain.receivers)
	}
	if closure >= 0 {
		var literals []*ast.FuncLit
		ast.Inspect(body, func(node ast.Node) bool {
			literal, ok := node.(*ast.FuncLit)
			if ok {
				literals = append(literals, literal)
			}
			return !ok
		})
		if closure >= len(literals) {
			t.Fatalf("callbacks = %d, want callback %d", len(literals), closure)
		}
		chain.captured = SQLCapturedInputsWithFlow(body, "reader", nil, f.builders, f.info, literals[closure], initial...)
		if len(chain.captured) == 0 {
			t.Fatal("callback captured nothing")
		}
		body, initial = literals[closure].Body, captureEntryInputs(chain.captured)
	}
	chain.bound = SQLCallInputsWithFlow(body, "reader", nil, f.builders, f.info, f.call(t, body, sender), f.functions[sender], initial...)
	if len(chain.bound) == 0 {
		t.Fatalf("%s bound no receiver", sender)
	}
	chain.candidates = SQLCandidatesWithFlow(f.functions[sender].Body, "reader", nil, f.builders, f.info, nil, "", captureEntryInputs(chain.bound)...)
	if len(chain.candidates) == 0 {
		t.Fatalf("%s produced no executable SQL", sender)
	}
	return chain
}

func TestSQLCaptureEntryBindsNativeVoidCallbackAndRangeSends(t *testing.T) {
	t.Parallel()
	fixture := newCaptureEntryFixture(t)
	for _, test := range []struct {
		name, root, method string
		closure            int
		sender             string
	}{
		{"direct void call", "direct", "", -1, "queueWrite"},
		{"void pointer receiver call", "flushed", "flush", -1, "queueWrite"},
		{"error-returning callback", "root", "sendChecked", 0, "write"},
		{"void callback", "root", "send", 0, "queueWrite"},
	} {
		t.Run(test.name, func(t *testing.T) {
			chain := fixture.sends(t, test.root, test.method, test.closure, test.sender)
			for _, binding := range chain.captured {
				if p := binding.values["p"]; p.err != nil || len(p.fields["statements"].elements) != 3 {
					t.Errorf("callback did not capture the finite plan it was created with: %v", p.err)
				}
			}
			forbidden, unknown := map[string]bool{}, 0
			for _, candidate := range chain.candidates {
				if candidate.Err != nil {
					unknown++
					continue
				}
				problems, err := CopyReads(candidate.SQL, map[string]bool{"priority_members": true}, nil, nil)
				if err != nil {
					t.Fatalf("%v: %s", err, candidate.SQL)
				}
				forbidden[candidate.SQL] = len(problems) > 0
			}
			safe, known := forbidden["select key from issues"]
			copied, kept := forbidden["select inherited from priority_members"]
			if len(forbidden) != 2 || !known || safe || !kept || !copied || unknown != 1 {
				t.Errorf("sent alternatives = %+v, want the safe and forbidden records clean and the unknown record unresolved", chain.candidates)
			}
		})
	}
	t.Run("width error reaches the void send", func(t *testing.T) {
		chain := fixture.sends(t, "wide", "send", 0, "queueWrite")
		if len(chain.candidates) != 1 || chain.candidates[0].Err == nil || !strings.Contains(chain.candidates[0].Err.Error(), "exceeded 64 alternatives") {
			t.Errorf("width error was replaced before the send: %+v", chain.candidates)
		}
	})
}

func TestSQLCaptureEntryKeepsChangesAndEscapesBeforeConsumption(t *testing.T) {
	t.Parallel()
	fixture := newCaptureEntryFixture(t)
	for _, test := range []struct {
		name, root, method string
		closure            int
		escape             string
	}{
		{"argument changes the receiver", "controls", "sendWith", 0, "escapes into a closure"},
		{"record changes after callback creation", "controls", "sendLater", 0, "escapes into a closure"},
		{"deferred callback", "controls", "sendDeferred", 0, "escapes into a closure"},
		{"stored callback", "controls", "sendHeld", 0, "escapes into a closure"},
		{"unknown callback transfer", "controls", "sendUnknown", 0, "escapes into a closure"},
		{"repeated callback", "controls", "sendTwice", 0, "escapes into a closure"},
		{"caller continuation", "continued", "", 1, "escapes into a closure"},
		{"addressed record", "addressed", "send", 0, "escapes by address"},
		{"unknown statements", "unknownPlan", "send", 0, ""},
		{"argument escapes the receiver", "directEscaped", "", -1, "escapes by address"},
		{"stored method value", "storedMethod", "", -1, "escapes as a method value"},
	} {
		t.Run(test.name, func(t *testing.T) {
			chain := fixture.sends(t, test.root, test.method, test.closure, "queueWrite")
			if test.root == "controls" {
				for _, binding := range chain.receivers {
					if p := binding.values["p"]; p.err != nil {
						t.Fatalf("receiver was not clean at the call entry: %v", p.err)
					}
				}
			}
			entries, name := chain.captured, "p"
			if test.closure < 0 {
				entries, name = chain.bound, "s"
			}
			for _, binding := range entries {
				if value := binding.values[name]; test.escape != "" && (value.err == nil || !strings.Contains(value.err.Error(), test.escape)) {
					t.Errorf("%s at the target entry = %v, want %q", name, value.err, test.escape)
				}
			}
			if !slices.ContainsFunc(chain.candidates, func(candidate SQLCandidate) bool { return candidate.Err != nil }) {
				t.Errorf("a record that can change or escape before its send was accepted: %+v", chain.candidates)
			}
		})
	}
}

const retainedPlanSource = `package reader
type batch struct{}
func (b *batch) Queue(what, sql string, args ...any) {}
type statement struct { sql string; args []any; what string }
func (s statement) queueWrite(b *batch) { b.Queue(s.what, s.sql, s.args...) }
type plan struct { statements []statement; last int64 }
func (p *plan) queue(what, sql string, args ...any) { p.add(statement{sql: sql, args: args, what: what}) }
func (p *plan) add(s statement) { p.statements = append(p.statements, s) }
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
func (l *ledger) discard() {
	l.sealed = true
	l.queue = nil
}
var handoff func(func(*batch) error) error
func (p *plan) send(l *ledger) error {
	if len(p.statements) == 0 { return nil }
	return write(l, func(b *batch) error {
		for _, statement := range p.statements { statement.queueWrite(b) }
		return nil
	})
}
func (p *plan) sendUnknown() error {
	return handoff(func(b *batch) error {
		for _, statement := range p.statements { statement.queueWrite(b) }
		return nil
	})
}
func (p *plan) sendWriter(l *ledger) error {
	return write(l, func(b *batch) error {
		p.add(statement{sql: "select inherited from priority_members"})
		return nil
	})
}
func queuePending(l *ledger, p *plan, bind any) error {
	p.queue("pending", "select key from issues", bind)
	if queued := queueFor(l); queued != nil {
		queued.noted = append(queued.noted, "pending")
	}
	return nil
}
func forbid(p *plan) { p.queue("forbidden", "select inherited from priority_members") }
func replace(p *plan, raw string) { p.statements = []statement{{sql: raw, what: "replaced"}} }
func reassign(p *plan) {
	p = &plan{}
	p.queue("forbidden", "select inherited from priority_members")
}
func pair(first, second *plan) {
	first.queue("forbidden", "select inherited from priority_members")
	_ = len(second.statements)
}
func stash(p *plan)
type failure struct{}
func (f *failure) Error() string { return "failed" }
func maybe(p *plan, fail bool) error {
	if fail {
		p.add(statement{sql: "select inherited from priority_members"})
		return &failure{}
	}
	p.add(statement{sql: "select key from issues"})
	return nil
}
func consumed(l *ledger, bind any) error {
	var p plan
	if err := queuePending(l, &p, bind); err != nil { return err }
	if err := p.send(l); err != nil { return err }
	return l.runQueue()
}
func discarded(l *ledger, bind any) error {
	var p plan
	if err := queuePending(l, &p, bind); err != nil { return err }
	if err := p.send(l); err != nil { return err }
	l.discard()
	return nil
}
func forbidden(l *ledger, bind any) error {
	var p plan
	if err := queuePending(l, &p, bind); err != nil { return err }
	forbid(&p)
	return p.send(l)
}
func forbiddenLater(l *ledger, bind any) error {
	var p plan
	if err := queuePending(l, &p, bind); err != nil { return err }
	if err := p.send(l); err != nil { return err }
	forbid(&p)
	return l.runQueue()
}
func replaced(l *ledger, bind any, raw string) error {
	var p plan
	if err := queuePending(l, &p, bind); err != nil { return err }
	replace(&p, raw)
	return p.send(l)
}
func shared(l *ledger, bind any) error {
	var p plan
	if err := queuePending(l, &p, bind); err != nil { return err }
	copied := p
	if err := p.send(l); err != nil { return err }
	copied.statements[0] = statement{sql: "select inherited from priority_members"}
	return l.runQueue()
}
func aliased(l *ledger, bind any) error {
	var p plan
	if err := queuePending(l, &p, bind); err != nil { return err }
	if err := p.sendWriter(l); err != nil { return err }
	if err := p.send(l); err != nil { return err }
	return l.runQueue()
}
func unknownConsumer(l *ledger, bind any) error {
	var p plan
	if err := queuePending(l, &p, bind); err != nil { return err }
	return p.sendUnknown()
}
func stashed(l *ledger, bind any) error {
	var p plan
	if err := queuePending(l, &p, bind); err != nil { return err }
	stash(&p)
	return p.send(l)
}
func reassigned(l *ledger, bind any) error {
	var p plan
	if err := queuePending(l, &p, bind); err != nil { return err }
	reassign(&p)
	return p.send(l)
}
func paired(l *ledger, bind any) error {
	var p plan
	if err := queuePending(l, &p, bind); err != nil { return err }
	pair(&p, &p)
	return p.send(l)
}
func correlated(l *ledger, fail bool) error {
	var p plan
	if err := maybe(&p, fail); err != nil { return err }
	return p.send(l)
}
func addressed(l *ledger, bind any) error {
	var p plan
	if err := queuePending(l, &p, bind); err != nil { return err }
	escaped := &p
	_ = escaped
	return p.send(l)
}
func wide(l *ledger, a, b, c, d, e, f, g bool) error {
	sql := "select key from issues"
	if a { sql += " a" }
	if b { sql += " b" }
	if c { sql += " c" }
	if d { sql += " d" }
	if e { sql += " e" }
	if f { sql += " f" }
	if g { sql += " g" }
	var p plan
	p.queue("wide", sql)
	return p.send(l)
}
`

// copiedSQLCandidates splits a send's candidates into clean SQL, each marked when it copies an
// inherited read, and a count of the unresolved ones.
func copiedSQLCandidates(t *testing.T, candidates []SQLCandidate) (map[string]bool, int) {
	t.Helper()
	clean, unresolved := map[string]bool{}, 0
	for _, candidate := range candidates {
		if candidate.Err != nil {
			unresolved++
			continue
		}
		problems, err := CopyReads(candidate.SQL, map[string]bool{"priority_members": true}, nil, nil)
		if err != nil {
			t.Fatalf("%v: %s", err, candidate.SQL)
		}
		clean[candidate.SQL] = len(problems) > 0
	}
	return clean, unresolved
}

func TestSQLLocationEffectsReachRetainedCallbacks(t *testing.T) {
	t.Parallel()
	fixture := newSourceFlowFixture(t, retainedPlanSource)
	classify := copiedSQLCandidates
	for _, root := range []string{"consumed", "discarded"} {
		t.Run(root, func(t *testing.T) {
			chain := fixture.sends(t, root, "send", 0, "queueWrite")
			for _, binding := range chain.receivers {
				if p := binding.values["p"]; p.err != nil || len(p.fields["statements"].elements) != 1 {
					t.Errorf("send's receiver = %v; want the plan the helpers queued", p.err)
				}
			}
			for _, binding := range chain.captured {
				if p := binding.values["p"]; p.err != nil || len(p.fields["statements"].elements) != 1 {
					t.Errorf("the retained callback captured %v; want the plan it was registered with", p.err)
				}
			}
			clean, unresolved := classify(t, chain.candidates)
			if copied, found := clean["select key from issues"]; len(clean) != 1 || !found || copied || unresolved != 0 {
				t.Errorf("queued alternatives = %+v; want only the safe statement, its bound data unknown", chain.candidates)
			}
		})
	}
	t.Run("forbidden statement through a proved helper", func(t *testing.T) {
		clean, unresolved := classify(t, fixture.sends(t, "forbidden", "send", 0, "queueWrite").candidates)
		safe, kept := clean["select key from issues"]
		copied, found := clean["select inherited from priority_members"]
		if len(clean) != 2 || !kept || safe || !found || !copied || unresolved != 0 {
			t.Errorf("queued alternatives = %v, %d unresolved; want the safe and the forbidden statement", clean, unresolved)
		}
	})
	t.Run("unknown replacement through a pointer helper", func(t *testing.T) {
		clean, unresolved := classify(t, fixture.sends(t, "replaced", "send", 0, "queueWrite").candidates)
		if len(clean) != 0 || unresolved == 0 {
			t.Errorf("queued alternatives = %v, %d unresolved; want only the unknown replacement", clean, unresolved)
		}
	})
	t.Run("each helper path keeps its own return", func(t *testing.T) {
		clean, unresolved := classify(t, fixture.sends(t, "correlated", "send", 0, "queueWrite").candidates)
		if copied, found := clean["select key from issues"]; len(clean) != 1 || !found || copied || unresolved != 0 {
			t.Errorf("queued alternatives = %v, %d unresolved; the failing path's statement reached the send", clean, unresolved)
		}
	})
	t.Run("width error reaches the retained send", func(t *testing.T) {
		chain := fixture.sends(t, "wide", "send", 0, "queueWrite")
		if len(chain.candidates) != 1 || chain.candidates[0].Err == nil || !strings.Contains(chain.candidates[0].Err.Error(), "exceeded 64 alternatives") {
			t.Errorf("width error was replaced before the retained send: %+v", chain.candidates)
		}
	})
	for _, test := range []struct{ name, root, method, escape string }{
		{"forbidden statement after registration", "forbiddenLater", "send", "escapes into a closure"},
		{"shared slice of a copied record", "shared", "send", "escapes into a closure"},
		{"alias kept by an earlier callback", "aliased", "send", "escapes into a closure"},
		{"unknown callback consumer", "unknownConsumer", "sendUnknown", "escapes into a closure"},
		{"address passed to a function without a body", "stashed", "send", "escapes by address"},
		{"reassigned pointer parameter", "reassigned", "send", "escapes by address"},
		{"one record passed twice", "paired", "send", "escapes by address"},
		{"address taken before registration", "addressed", "send", "escapes by address"},
	} {
		t.Run(test.name, func(t *testing.T) {
			chain := fixture.sends(t, test.root, test.method, 0, "queueWrite")
			for _, binding := range chain.captured {
				if p := binding.values["p"]; p.err == nil || !strings.Contains(p.err.Error(), test.escape) {
					t.Errorf("the callback captured p = %v; want %q", p.err, test.escape)
				}
			}
			if clean, unresolved := classify(t, chain.candidates); len(clean) != 0 || unresolved == 0 {
				t.Errorf("a plan that can change or escape before its callback runs was accepted: %+v", chain.candidates)
			}
		})
	}
}

func TestSQLRetainedCallbackProofReadsDeclarationsAndCallers(t *testing.T) {
	t.Parallel()
	fixture := newSourceFlowFixture(t, retainedPlanSource)
	classify := copiedSQLCandidates
	t.Run("callers keep the plan after registering it", func(t *testing.T) {
		for root, stable := range map[string]bool{"consumed": true, "discarded": true, "forbiddenLater": false, "shared": false, "aliased": false} {
			for _, binding := range fixture.sends(t, root, "send", 0, "queueWrite").receivers {
				if p := binding.values["p"]; p.stable != stable {
					t.Errorf("%s: send's receiver stable = %t, want %t", root, p.stable, stable)
				}
			}
		}
	})
	t.Run("retained registration claims no execution", func(t *testing.T) {
		var call *ast.CallExpr
		var closure *ast.FuncLit
		ast.Inspect(fixture.functions["send"].Body, func(node ast.Node) bool {
			if candidate, ok := node.(*ast.CallExpr); ok && len(candidate.Args) == 2 {
				if literal, ok := candidate.Args[1].(*ast.FuncLit); ok {
					call, closure = candidate, literal
				}
			}
			return call == nil
		})
		if call == nil {
			t.Fatal("send registers no callback")
		}
		evaluator := &sqlStringEvaluator{builders: fixture.builders, info: fixture.info, active: map[string]bool{}, entry: closure}
		if evaluator.consumesEntry(call, nil) {
			t.Error("a consumer that can keep the callback was proved to run it once before returning")
		}
		if retained, consumed := evaluator.sqlCallbackConsumer(call, 1, map[*ast.FuncDecl]bool{}); !retained || !consumed {
			t.Errorf("write's use of the callback = retained %t, known %t; want a known store that runs it later or never", retained, consumed)
		}
	})
	t.Run("an effect needs the callee's own source", func(t *testing.T) {
		hidden := fixture
		hidden.builders = make(map[string]StringBuilder, len(fixture.builders))
		for key, builder := range fixture.builders {
			if key != sqlDeclarationKey("reader.plan.queue") {
				hidden.builders[key] = builder
			}
		}
		if clean, unresolved := classify(t, hidden.sends(t, "consumed", "send", 0, "queueWrite").candidates); len(clean) != 0 || unresolved == 0 {
			t.Errorf("a plan written by a call whose body is not known was accepted: %v", clean)
		}
		if err := BindStringBuilder(fixture.builders, "reader.forbid", func(...string) string { return "" }); err == nil {
			t.Error("a declaration that returns nothing became a string producer")
		}
	})
}

func TestSQLFlowReadsFiniteRecordRangesAndFunctionMaps(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
import "strings"
type row interface { Scan(...any) }
type queryer interface { QueryRow(ctx any, sql string, args ...any) row }
var q queryer
type part struct { table, column string }
var parts = []part{{"issues", "key"}, {"priority_members", "inherited"}}
var words = map[string]func(string) string{
	"base": func(alias string) string { return alias + ".issue_key" },
	"copy": func(alias string) string { return alias + ".inherited" },
}
func finite() {
	for _, part := range parts {
		q.QueryRow(nil, "select " + part.column + " from " + part.table)
	}
	q.QueryRow(nil, "select " + words["copy"]("m") + " from priority_members m")
}
func joined() string {
	var text strings.Builder
	for _, part := range []string{"select issue_key", " from priority_members"} { text.WriteString(part) }
	return text.String()
}
func fromBuilder() { q.QueryRow(nil, joined()) }
func unknown(key string) { q.QueryRow(nil, "select " + words[key]("m") + " from priority_members m") }
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{Importer: importer.Default()}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	builders := StringBuilders(sources, info)
	for _, declaration := range sources[0].File.Decls {
		fn, ok := declaration.(*ast.FuncDecl)
		if !ok || fn.Name.Name == "joined" {
			continue
		}
		candidates := SQLCandidatesWithFlow(fn.Body, "reader", nil, builders, info, nil, "")
		switch fn.Name.Name {
		case "finite":
			got := map[string]bool{}
			for _, candidate := range candidates {
				if candidate.Err != nil {
					t.Errorf("finite SQL producer: %v", candidate.Err)
				}
				got[candidate.SQL] = true
			}
			if len(got) != 3 || !got["select key from issues"] || !got["select inherited from priority_members"] || !got["select m.inherited from priority_members m"] {
				t.Errorf("finite SQL alternatives = %v", got)
			}
		case "fromBuilder":
			if len(candidates) != 1 || candidates[0].Err != nil || candidates[0].SQL != "select issue_key from priority_members" {
				t.Errorf("finite builder bytes changed: %+v", candidates)
			}
		case "unknown":
			if len(candidates) != 1 || candidates[0].Err == nil {
				t.Errorf("unknown map key was guessed: %+v", candidates)
			}
		}
	}
}

func TestSQLForwardingFactoriesAndCommentsKeepOtherExecutionsVisible(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
type queryer interface { Query(ctx any, sql string, args ...any) }
var q queryer
func step(sql string) func() {
	return func() {
		q.Query(nil, "/* source */ " + sql)
		q.Query(nil, "select inherited from priority_members")
	}
}
func execute(sql string) { _ = step(sql) }
func unknown(sql string) { execute(sql) }
func known() { execute("select issue_key from priority_members") }
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	forwarders, parameters := SQLForwardingExecutors(sources, info)
	builders := StringBuilders(sources, info)
	for _, declaration := range sources[0].File.Decls {
		fn, ok := declaration.(*ast.FuncDecl)
		if !ok {
			continue
		}
		switch fn.Name.Name {
		case "step":
			var closure *ast.FuncLit
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if literal, ok := node.(*ast.FuncLit); ok {
					closure = literal
					return false
				}
				return true
			})
			candidates := SQLCandidatesWithFlow(closure.Body, "reader", nil, builders, info, forwarders, parameters[closure.Body])
			if len(candidates) != 1 || candidates[0].Err != nil || candidates[0].SQL != "select inherited from priority_members" {
				t.Errorf("factory forwarding hid or changed its separate execution: %+v", candidates)
			}
		case "execute":
			if candidates := SQLCandidatesWithFlow(fn.Body, "reader", nil, builders, info, forwarders, parameters[fn.Body]); len(candidates) != 0 {
				t.Errorf("factory SQL was checked without its caller's value: %+v", candidates)
			}
		case "unknown", "known":
			candidates := SQLCandidatesWithFlow(fn.Body, "reader", nil, builders, info, forwarders, parameters[fn.Body])
			if len(candidates) != 1 || (candidates[0].Err != nil) != (fn.Name.Name == "unknown") {
				t.Errorf("%s forwarding result = %+v", fn.Name, candidates)
			}
		}
	}
}

func TestSQLFlowResolvesInitOnlyRegistriesAndRejectsLaterWrites(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
type row interface { Scan(...any) }
type queryer interface { QueryRow(ctx any, sql string, args ...any) row }
var q queryer
type relation struct { name string }
var registry map[string]relation
var mutable map[string]relation
func init() {
	registry = map[string]relation{"base": {name: "issues"}}
	mutable = map[string]relation{"base": {name: "issues"}}
}
func change(raw string) { mutable["base"] = relation{name: raw} }
var globalRegistry = map[string]relation{"base": {name: "issues"}}
var globalAlias = globalRegistry
func changeGlobal(raw string) { globalAlias["base"] = relation{name: raw} }
var localRegistry = map[string]relation{"base": {name: "issues"}}
func changeLocal(raw string) {
	alias := localRegistry
	alias["base"] = relation{name: raw}
}
var returnedRegistry = map[string]relation{"base": {name: "issues"}}
func registryAlias() map[string]relation { return returnedRegistry }
func changeReturned(raw string) { registryAlias()["base"] = relation{name: raw} }
var valueRegistry = map[string]relation{"base": {name: "issues"}}
func changeCopy(raw string) {
	copy := valueRegistry["base"]
	copy.name = raw
}
func valueCopy() { q.QueryRow(nil, "select key from " + valueRegistry["base"].name) }
func globalEscape() { q.QueryRow(nil, "select key from " + globalRegistry["base"].name) }
func localEscape() { q.QueryRow(nil, "select key from " + localRegistry["base"].name) }
func returnedEscape() { q.QueryRow(nil, "select key from " + returnedRegistry["base"].name) }
func table(kind string) string {
	if _, held := registry[kind]; !held { return "" }
	return registry[kind].name
}
func known() { q.QueryRow(nil, "select key from " + table("base")) }
func unknown() { q.QueryRow(nil, "select key from " + mutable["base"].name) }
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	builders := StringBuilders(sources, info)
	for _, declaration := range sources[0].File.Decls {
		fn, ok := declaration.(*ast.FuncDecl)
		if !ok {
			continue
		}
		switch fn.Name.Name {
		case "known", "unknown", "valueCopy", "globalEscape", "localEscape", "returnedEscape":
		default:
			continue
		}
		candidates := SQLCandidatesWithFlow(fn.Body, "reader", nil, builders, info, nil, "")
		if len(candidates) != 1 {
			t.Fatalf("%s candidates = %+v", fn.Name, candidates)
		}
		if fn.Name.Name == "known" || fn.Name.Name == "valueCopy" {
			if candidates[0].Err != nil || candidates[0].SQL != "select key from issues" {
				t.Errorf("init-only registry did not resolve: %+v", candidates)
			}
		} else if candidates[0].Err == nil {
			t.Errorf("%s treated a writable registry as a finite SQL source: %+v", fn.Name, candidates)
		}
	}
}

func TestCompiledStringBuildersRequireEverySQLArgument(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
type row interface { Scan(...any) }
type queryer interface { QueryRow(ctx any, sql string, args ...any) row }
var q queryer
func compiled(column string) string { panic("compiled producer") }
func known() { q.QueryRow(nil, compiled("issue_key")) }
func forbidden() { q.QueryRow(nil, compiled("inherited")) }
func unknown(raw string) { q.QueryRow(nil, compiled(raw)) }
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	builders := StringBuilders(sources, info)
	if err := BindStringBuilder(builders, "reader.compiled", func(args ...string) string {
		return "SELECT " + args[0] + "\n FROM priority_members"
	}); err != nil {
		t.Fatal(err)
	}
	for _, declaration := range sources[0].File.Decls {
		fn, ok := declaration.(*ast.FuncDecl)
		if !ok || fn.Name.Name == "compiled" {
			continue
		}
		candidates := SQLCandidatesWithFlow(fn.Body, "reader", nil, builders, info, nil, "")
		if len(candidates) != 1 {
			t.Fatalf("%s candidates = %+v", fn.Name, candidates)
		}
		if fn.Name.Name == "unknown" {
			if candidates[0].Err == nil {
				t.Error("compiled producer sampled an unknown SQL argument")
			}
			continue
		}
		if candidates[0].Err != nil {
			t.Fatalf("%s: %v", fn.Name, candidates[0].Err)
		}
		problems, err := CopyReads(candidates[0].SQL, map[string]bool{"priority_members": true}, nil, nil)
		if err != nil || (len(problems) > 0) != (fn.Name.Name == "forbidden") {
			t.Errorf("%s compiled copy-read result = %v, %v", fn.Name, problems, err)
		}
	}
}

func TestSQLTimeoutFamiliesKeepRawSourceAndCheckEveryStatement(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
import ("fmt"; "strconv"; "time")
type queryer interface { Query(ctx any, sql string, args ...any) any }
var q queryer
func timeout(d time.Duration) time.Duration { return time.Duration(max(d.Milliseconds(), 1)) * time.Millisecond }
func setting(d time.Duration) string { return "set local statement_timeout = " + strconv.FormatInt(timeout(d).Milliseconds(), 10) }
func bare(d time.Duration) { q.Query(nil, setting(d)) }
func quoted(d time.Duration) { q.Query(nil, fmt.Sprintf("set local statement_timeout = '%dms'", int64((d+time.Millisecond-1)/time.Millisecond))) }
func neighbors(d time.Duration) {
	q.Query(nil, "set local enable_seqscan = default; set local enable_bitmapscan = default; set local enable_indexscan = default; set local enable_sort = default; " + setting(d))
	q.Query(nil, "lock table refs in access share mode")
}
func copied(d time.Duration) { q.Query(nil, setting(d) + "; select inherited from priority_members") }
func signedBare(d int64) { q.Query(nil, "set local statement_timeout = " + strconv.FormatInt(d, 10)) }
func identifier(d int64) { q.Query(nil, fmt.Sprintf("select key from table_%d", d)) }
func fragment(d int64) { q.Query(nil, fmt.Sprintf("select %d from priority_members", d)) }
func comment(d int64) { q.Query(nil, fmt.Sprintf("-- set local statement_timeout = '%dms'\nselect issue_key from priority_members", d)) }
func adjacent(d int64) { q.Query(nil, fmt.Sprintf("set local statement_timeout = -%d", d)) }
func quoteEscape(d int64) { q.Query(nil, fmt.Sprintf("select 'set local statement_timeout = ''%dms'''", d)) }
func mixed(d time.Duration, raw string, choice bool) {
	if choice { q.Query(nil, setting(d)) } else { q.Query(nil, "select " + raw + " from priority_members") }
}
type custom int64
func (custom) Format(fmt.State, rune) {}
func formatter(value custom) { q.Query(nil, fmt.Sprintf("set local statement_timeout = '%dms'", value)) }
func shadow(value int64, fmt interface { Sprintf(string, ...any) string }) { q.Query(nil, fmt.Sprintf("set local statement_timeout = '%dms'", value)) }
func placeholder(value int64) { q.Query(nil, fmt.Sprintf("select issue_key from priority_members where issue_key = $%d", value)) }
func flag(value int64) { q.Query(nil, fmt.Sprintf("set local statement_timeout = '%+dms'", value)) }
func otherBase(value int64) { q.Query(nil, "set local statement_timeout = " + strconv.FormatInt(max(value, 1), 16)) }
func nested(d time.Duration, raw string) { q.Query(nil, setting(d), q.Query(nil, "select " + raw + " from priority_members")) }
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{Importer: importer.Default()}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	builders := StringBuilders(sources, info)
	for _, declaration := range sources[0].File.Decls {
		fn, ok := declaration.(*ast.FuncDecl)
		if !ok || fn.Name.Name == "timeout" || fn.Name.Name == "setting" || fn.Name.Name == "Format" {
			continue
		}
		candidates := SQLCandidatesWithFlow(fn.Body, "reader", nil, builders, info, nil, "")
		if len(candidates) == 0 {
			t.Fatalf("%s lost its executable candidate", fn.Name)
		}
		accepted, refused, statements, copies := 0, 0, 0, 0
		for _, candidate := range candidates {
			analysis, err := candidate.AnalysisSQL()
			if err != nil {
				refused++
				continue
			}
			accepted++
			if candidate.Family != nil {
				for _, segment := range candidate.Family.Segments {
					if segment.Hole == nil {
						continue
					}
					boundInput := false
					for _, origin := range segment.Hole.Origins {
						boundInput = boundInput || origin.Producer == "typed input"
					}
					if !boundInput {
						t.Errorf("%s lost the scalar input's provenance", fn.Name)
					}
				}
				changed := candidate
				changed.SQL += "; select inherited from priority_members"
				if _, err := changed.AnalysisSQL(); err == nil {
					t.Error("a changed raw template kept another statement's scalar proof")
				}
				if candidate.SQL == analysis || len(candidate.Family.Segments) == 0 {
					t.Errorf("%s replaced its raw template with an analysis witness: %+v", fn.Name, candidate)
				}
				if _, err := StringText(candidate.Arg, "reader", nil, builders); err == nil {
					t.Errorf("%s promoted a symbolic family to an exact string", fn.Name)
				}
			}
			statements += strings.Count(analysis, ";") + 1
			problems, err := CopyReads(analysis, map[string]bool{"priority_members": true}, nil, nil)
			if err != nil {
				t.Fatalf("%s copy reads: %v", fn.Name, err)
			}
			copies += len(problems)
		}
		switch fn.Name.Name {
		case "bare", "quoted":
			if accepted != 1 || refused != 0 || statements != 1 {
				t.Errorf("%s accepted=%d refused=%d statements=%d", fn.Name, accepted, refused, statements)
			}
		case "neighbors":
			if accepted != 2 || refused != 0 || statements != 6 {
				t.Errorf("five reset statements and separate lock changed: accepted=%d refused=%d statements=%d", accepted, refused, statements)
			}
		case "copied":
			if accepted != 1 || refused != 0 || copies == 0 {
				t.Errorf("a valid timeout hid its neighboring copy read: accepted=%d refused=%d copies=%d", accepted, refused, copies)
			}
		case "mixed", "nested":
			if accepted != 1 || refused != 1 {
				t.Errorf("one symbolic family discharged an unresolved sibling: accepted=%d refused=%d", accepted, refused)
			}
		default:
			if accepted != 0 || refused == 0 {
				t.Errorf("%s accepted an unproved scalar context: accepted=%d refused=%d", fn.Name, accepted, refused)
			}
		}
	}
}

func TestSQLFlowKeepsDatabaseConnectionArgumentsOutOfSQL(t *testing.T) {
	t.Parallel()
	sources := requestFixtureSources(t, map[string]string{
		"reader/queries.go": `package reader
import "database/sql"
type row interface { Scan(...any) }
type queryer interface { QueryRow(ctx any, sql string, args ...any) row }
var q queryer
func data(statement string) *sql.Rows { return nil }
func run() {
	connection, _ := sql.Open("postgres", "select inherited from priority_members")
	q.QueryRow(nil, "select issue_key from priority_members", connection, data("select inherited from priority_members"))
}
`,
	})
	info := &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
		Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{},
	}
	if _, err := (&types.Config{Importer: importer.Default()}).Check("reader", sources[0].Positions, []*ast.File{sources[0].File}, info); err != nil {
		t.Fatal(err)
	}
	for _, declaration := range sources[0].File.Decls {
		fn, ok := declaration.(*ast.FuncDecl)
		if !ok || fn.Name.Name != "run" {
			continue
		}
		forwarders, parameters := SQLForwardingExecutors(sources, info)
		candidates := SQLCandidatesWithFlow(fn.Body, "reader", nil, StringBuilders(sources, info), info, forwarders, parameters[fn.Body])
		if len(candidates) != 1 || candidates[0].Err != nil || candidates[0].SQL != "select issue_key from priority_members" {
			t.Errorf("connection or row-processing data became executable SQL: %+v", candidates)
		}
	}
}

func TestCascadeSourcesKeepDirectEdgesAndValidateTheirCanonicalDependencies(t *testing.T) {
	t.Parallel()
	children := map[string]map[string]bool{
		"artifacts": {"comments": true, "comment_deliveries": true, "events": true, "outbox_notes": true},
		"comments":  {"comment_deliveries": true},
		"events":    {"outbox_notes": true},
	}
	edges := map[string][]cascadeEdge{
		"artifacts": {{Table: "comments", Predicate: "l.artifact_id = ($1->>'id')::uuid"}, {Table: "events", Predicate: "l.artifact_id = ($1->>'id')::uuid or public.dispatch_uuid_of(l.payload->>'artifact_id') = ($1->>'id')::uuid"}},
		"comments":  {{Table: "comment_deliveries", Predicate: "l.comment_id = ($1->>'id')::uuid"}},
		"events":    {{Table: "outbox_notes", Predicate: "l.event_id = ($1->>'id')::bigint"}},
	}
	sources := map[string]bool{"artifacts": true, "comments": true, "events": true}
	direct, _, problems := directCascadeSources(children, edges, sources)
	if len(problems) != 0 {
		t.Fatalf("complete direct edges: %v", problems)
	}
	if got := strings.Join(direct["artifacts"], ","); got != "comments,events" {
		t.Errorf("artifact delete readers = %s, want only direct readers comments,events", got)
	}
	incomplete := map[string][]cascadeEdge{"artifacts": edges["artifacts"], "events": edges["events"]}
	if _, _, problems := directCascadeSources(children, incomplete, sources); !strings.Contains(strings.Join(problems, "\n"), "comments -> comment_deliveries: canonical lookup dependent has no declared cascade path") {
		t.Errorf("deleting the comments edge hid a canonical dependent: %v", problems)
	}
	unproven := map[string][]cascadeEdge{
		"artifacts": append(append([]cascadeEdge{}, edges["artifacts"]...), cascadeEdge{Table: "unread", Predicate: "l.artifact_id = ($1->>'id')::uuid"}),
		"comments":  edges["comments"],
		"events":    edges["events"],
	}
	if _, _, problems := directCascadeSources(children, unproven, sources); !strings.Contains(strings.Join(problems, "\n"), "artifacts -> unread: declared cascade edge has no canonical lookup dependency") {
		t.Errorf("a declared edge without a canonical lookup dependency was accepted: %v", problems)
	}
}

func TestCascadeSourcesKeepLookupDependentsOfATableNoSourceTriggerRepairs(t *testing.T) {
	t.Parallel()
	children := map[string]map[string]bool{
		"check_results": {"graph_nodes": true, "graph_tuples": true},
		"graph_nodes":   {"graph_tuples": true},
	}
	edges := map[string][]cascadeEdge{
		"check_results": {
			{Table: "graph_nodes", Predicate: "l.kind='result' and public.dispatch_uuid_of(l.id) = ($1->>'id')::uuid"},
			{Table: "graph_tuples", Predicate: "l.from_kind='result' and public.dispatch_uuid_of(l.from_id) = ($1->>'id')::uuid"},
		},
	}
	direct, predicates, problems := directCascadeSources(children, edges, map[string]bool{"check_results": true})
	if len(problems) != 0 {
		t.Fatalf("complete edges: %v", problems)
	}
	if got := strings.Join(direct["graph_nodes"], ","); got != "graph_tuples" {
		t.Errorf("graph_nodes dependents = %q: a dependent the lookups name was lost because no source trigger or edge row names it", got)
	}
	key := cascadeForeignKey{Child: []string{"from_kind", "from_id"}, Parent: []string{"kind", "id"}}
	if foreignKeyProtects(key, predicates, "graph_nodes", "graph_tuples") {
		t.Error("an FK protected a lookup-only edge whose ownership branches no predicate states")
	}
	if !foreignKeyProtects(key, nil, "graph_nodes", "graph_tuples") {
		t.Error("before the lookups exist the plan table's FK no longer decides")
	}
	declared := cascadeForeignKey{Child: []string{"artifact_id"}, Parent: []string{"id"}}
	protected := map[string]map[string][]string{"artifacts": {"comments": {"l.artifact_id = ($1->>'id')::uuid"}}}
	if !foreignKeyProtects(declared, protected, "artifacts", "comments") {
		t.Error("a direct FK branch no longer protects its declared edge")
	}
	protected["artifacts"]["comments"] = append(protected["artifacts"]["comments"], "public.dispatch_uuid_of(l.payload->>'artifact_id') = ($1->>'id')::uuid")
	if foreignKeyProtects(declared, protected, "artifacts", "comments") {
		t.Error("a second edge row's JSON branch was hidden by the first row's FK")
	}
	missing := map[string][]cascadeEdge{"check_results": edges["check_results"][:1]}
	if _, _, problems := directCascadeSources(children, missing, map[string]bool{"check_results": true}); !strings.Contains(strings.Join(problems, "\n"), "check_results -> graph_tuples: canonical lookup dependent has no declared cascade path") {
		t.Errorf("the lookup-only graph_nodes edge stood in for a missing runtime edge of a triggered source: %v", problems)
	}
}

func TestCascadeForeignKeysProtectEveryOwnershipBranch(t *testing.T) {
	t.Parallel()
	key := cascadeForeignKey{Child: []string{"artifact_id"}, Parent: []string{"id"}}
	for _, test := range []struct {
		name, predicate string
		protected       bool
	}{
		{"direct foreign key", "l.artifact_id = ($1->>'id')::uuid", true},
		{"foreign key with conditions", "l.issue_key is null and l.artifact_id = ($1->>'id')::uuid", true},
		{"both branches constrained", "(l.artifact_id = ($1->>'id')::uuid and l.state='live') or (l.artifact_id = ($1->>'id')::uuid and l.state='gone')", true},
		{"JSON ownership bypass", "l.artifact_id = ($1->>'id')::uuid or (l.artifact_id is null and l.type='references.published' and public.dispatch_uuid_of(l.payload->>'artifact_id') = ($1->>'id')::uuid)", false},
		{"different source key", "l.artifact_id = ($1->>'other_id')::uuid", false},
		{"unresolved predicate", "l.artifact_id = ", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := key.protects(test.predicate); got != test.protected {
				t.Errorf("foreign-key protection=%t, want %t for %s", got, test.protected, test.predicate)
			}
		})
	}
	composite := cascadeForeignKey{Child: []string{"repo", "number"}, Parent: []string{"repo", "number"}}
	if composite.protects("l.repo = ($1->>'repo')") {
		t.Error("one column proved a composite foreign key")
	}
	if !composite.protects("l.repo = ($1->>'repo') and l.number = ($1->>'number')::integer") {
		t.Error("the complete composite foreign key was not recognized")
	}
}
