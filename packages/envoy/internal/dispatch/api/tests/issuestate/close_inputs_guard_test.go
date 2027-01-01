//go:build testhooks

package issuestate_test

import (
	"fmt"
	"go/ast"
	"go/build/constraint"
	"go/parser"
	"go/token"
	"io/fs"
	pathpkg "path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/testcheckout"
)

// TestEveryWriteOfACloseCheckInputOwesTheRefusedCloseAWake reads the tables that the close decision
// reads from the statement that reads them (core.CloseViewStatementsForTest), finds each Go
// statement of Dispatch that inserts, updates or deletes rows of one of them, and wants the
// declaration that holds the statement, or the function that runs it, to call
// store.OweCloseInputs. A write that needs no wake is in closeInputWriteReasons, with the reason.
// A reason whose write is gone, or whose write calls the helper now, is stale.
func TestEveryWriteOfACloseCheckInputOwesTheRefusedCloseAWake(t *testing.T) {
	t.Parallel()
	inputs := closeViewTables(t)
	for _, want := range []string{"branch_commits", "check_results", "commit_holds", "projects", "pull_request_heads"} {
		if !slices.Contains(inputs, want) {
			t.Fatalf("control: the close view names no table %s, so its tables cannot be read; it names %v", want, inputs)
		}
	}
	sites := closeInputWriteSites(t, testcheckout.In(t, "../../.."), inputs)
	if len(sites) == 0 {
		t.Fatalf("UNKNOWN: the scan found no Go write of the close view's tables %v", inputs)
	}
	if !sites["branch_commits delivery/branch.go:writeBranchCommit"].owes {
		t.Fatalf("control: the scan does not see writeBranchCommit call store.OweCloseInputs; it found %v", sites)
	}
	t.Logf("the close check's inputs, from the close view: %v", inputs)
	for _, key := range slices.Sorted(mapKeys(sites)) {
		_, exempt := closeInputWriteReasons[key]
		if !sites[key].owes && !exempt {
			t.Errorf("%s writes an input of the close check and calls no store.OweCloseInputs: call it in the write's transaction, or name the write in closeInputWriteReasons with the reason it changes no input that a refused close reads", key)
		}
	}
	if t.Failed() {
		for _, key := range slices.Sorted(mapKeys(sites)) {
			t.Logf("site %s owes=%t %s", key, sites[key].owes, sites[key].why)
		}
	}
	for _, key := range slices.Sorted(mapKeys(closeInputWriteReasons)) {
		site, found := sites[key]
		switch {
		case !found:
			t.Errorf("closeInputWriteReasons names %s, which writes no input of the close check now: remove it", key)
		case site.owes:
			t.Errorf("closeInputWriteReasons names %s, which calls store.OweCloseInputs (%s): remove it", key, site.why)
		}
	}
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for key := range m {
			if !yield(key) {
				return
			}
		}
	}
}

var (
	closeViewNamed = regexp.MustCompile(`(?i)\b(?:from|join)\s+(?:only\s+)?(public\.)?([a-z_][a-z0-9_]*)\b(\s*\()?`)
	closeViewCTE   = regexp.MustCompile(`(?i)\b([a-z_][a-z0-9_]*)\s*(?:\([^()]*\))?\s+as\s+(?:not\s+)?(?:materialized\s+)?\(`)
	closeWrite     = regexp.MustCompile(`(?is)\b(insert\s+into|update|delete\s+from)\s+(?:only\s+)?(?:public\.)?([a-z_][a-z0-9_]*)\b`)
	closeUpdateSet = regexp.MustCompile(`(?is)^\s+(?:(?:as\s+)?[a-z_][a-z0-9_]*\s+)?set\b`)
	versioned      = regexp.MustCompile(`^v[0-9]+$`)
)

// closeViewTables is every table that the close view statement names in a from or a join, as the
// database of a test server holds them, and every table that a view it names reads, through any
// number of views. A name that a common table expression of the statement takes is that expression,
// unless the statement qualifies it with public.
func closeViewTables(t *testing.T) []string {
	t.Helper()
	named := map[string]bool{}
	for _, statement := range core.CloseViewStatementsForTest() {
		ctes := map[string]bool{}
		for _, match := range closeViewCTE.FindAllStringSubmatch(statement, -1) {
			ctes[strings.ToLower(match[1])] = true
		}
		for _, match := range closeViewNamed.FindAllStringSubmatch(statement, -1) {
			if name := strings.ToLower(match[2]); match[3] == "" && (match[1] != "" || !ctes[name]) {
				named[name] = true
			}
		}
	}
	_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	rows, err := database.Pool.Query(t.Context(), `
		with recursive read (oid) as (
			select c.oid from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
			where n.nspname = 'public' and c.relname = any($1)
			union
			select d.refobjid from read
			join pg_catalog.pg_class v on v.oid = read.oid and v.relkind in ('v', 'm')
			join pg_catalog.pg_rewrite r on r.ev_class = v.oid
			join pg_catalog.pg_depend d on d.classid = 'pg_catalog.pg_rewrite'::regclass and d.objid = r.oid
				and d.refclassid = 'pg_catalog.pg_class'::regclass and d.refobjid <> v.oid
		)
		select c.relname, c.relkind::text, n.nspname from read join pg_catalog.pg_class c on c.oid = read.oid
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		order by c.relname`, slices.Sorted(mapKeys(named)))
	if err != nil {
		t.Fatalf("read the relations the close view reads: %v", err)
	}
	defer rows.Close()
	var tables, views []string
	for rows.Next() {
		var name, kind, schema string
		if err := rows.Scan(&name, &kind, &schema); err != nil {
			t.Fatal(err)
		}
		switch {
		case kind == "v" || kind == "m":
			views = append(views, name)
		case schema != "public":
			t.Errorf("the close view reads %s.%s, outside the schema public: list what it reads as the close check's inputs", schema, name)
		case kind == "r" || kind == "p":
			tables = append(tables, name)
		default:
			t.Errorf("the close view reads %s, a relation of kind %s: list what it reads as the close check's inputs", name, kind)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	t.Logf("the close view reads the views %v", views)
	return tables
}

// closeInputWriteSites scans the Go files of Dispatch under root that a serving build compiles,
// and returns each write of an input table as "<table> <path>:<function>", owing where that function
// calls store.OweCloseInputs or a function that calls it, or where each of its callers owes. A write held in a package-level const or
// var, or built by a function that returns only a string, is a write of each function that names
// it, through any number of such names.
func closeInputWriteSites(t *testing.T, root string, inputs []string) map[string]closeInputSite {
	t.Helper()
	type file struct {
		path string
		ast  *ast.File
	}
	var files []file
	fset := token.NewFileSet()
	if err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if entry.IsDir() {
			base := entry.Name()
			if base == "testdata" || base == "node_modules" || base == "web" || strings.HasSuffix(base, "test") || base == "tests" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.Contains(entry.Name(), "testhooks") {
			return nil
		}
		parsed, err := parser.ParseFile(fset, path, nil, parser.ParseComments)
		if err != nil {
			return err
		}
		// CommentGroup.Text drops directives such as //go:build, so read each comment's own text, and
		// keep a file the serving build compiles: one whose constraint holds without testhooks.
		for _, group := range parsed.Comments {
			for _, comment := range group.List {
				if comment.Pos() >= parsed.Package || !constraint.IsGoBuild(comment.Text) {
					continue
				}
				expr, err := constraint.Parse(comment.Text)
				if err != nil {
					return fmt.Errorf("read the build constraint of %s: %w", path, err)
				}
				if !expr.Eval(func(tag string) bool { return tag != "testhooks" && tag != "ignore" }) {
					return nil
				}
			}
		}
		files = append(files, file{path: filepath.ToSlash(rel), ast: parsed})
		return nil
	}); err != nil {
		t.Fatalf("read the Go files under %s: %v", root, err)
	}
	literalWrites := func(node ast.Node) map[string]bool {
		tables := map[string]bool{}
		ast.Inspect(node, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			text, err := strconv.Unquote(lit.Value)
			if err != nil {
				return true
			}
			for _, match := range closeWrite.FindAllStringSubmatchIndex(text, -1) {
				verb, table := strings.ToLower(text[match[2]:match[3]]), strings.ToLower(text[match[4]:match[5]])
				if slices.Contains(inputs, table) && (verb != "update" || closeUpdateSet.MatchString(text[match[5]:])) {
					tables[table] = true
				}
			}
			return true
		})
		return tables
	}
	// A name a declaration uses is "<package dir>\x00<name>" for a package-level name, resolved through
	// the file's imports for a qualified one, and "\x00<name>" for a method or field named by a
	// selector on a value.
	pkgDirs := map[string]string{}
	for _, f := range files {
		pkgDirs[pathpkg.Dir(f.path)] = f.ast.Name.Name
	}
	// imported maps each import name of f to its directory for a package of this scan; an import of
	// another module maps to "", so a call through it is a call of no function here.
	imported := func(f file) map[string]string {
		dirs := map[string]string{}
		for _, spec := range f.ast.Imports {
			importPath, _ := strconv.Unquote(spec.Path.Value)
			dir, ok := strings.CutPrefix(importPath, closeInputsModule+"/")
			if !ok {
				name := pathpkg.Base(importPath)
				if versioned.MatchString(name) {
					name = pathpkg.Base(pathpkg.Dir(importPath))
				}
				name, _, _ = strings.Cut(strings.TrimPrefix(name, "go-"), ".")
				if spec.Name != nil {
					name = spec.Name.Name
				}
				dirs[name] = ""
				continue
			}
			name, known := pkgDirs[dir]
			if spec.Name != nil {
				name, known = spec.Name.Name, true
			}
			if known {
				dirs[name] = dir
			}
		}
		return dirs
	}
	funcName := func(decl *ast.FuncDecl) (string, bool) {
		if decl.Recv == nil || len(decl.Recv.List) == 0 {
			return decl.Name.Name, false
		}
		recv := decl.Recv.List[0].Type
		if star, ok := recv.(*ast.StarExpr); ok {
			recv = star.X
		}
		if index, ok := recv.(*ast.IndexExpr); ok {
			recv = index.X
		}
		if ident, ok := recv.(*ast.Ident); ok {
			return ident.Name + "." + decl.Name.Name, true
		}
		return decl.Name.Name, true
	}
	// A function builds a statement when it has no receiver, its first result is a string, and it
	// runs no statement itself: versions.Insert returns the statement, its arguments and an error.
	runs := []string{"Exec", "Query", "QueryRow", "SendBatch", "CopyFrom", "Queue"}
	builds := func(decl *ast.FuncDecl) bool {
		results := decl.Type.Results
		if decl.Recv != nil || results == nil || len(results.List) == 0 {
			return false
		}
		if ident, ok := results.List[0].Type.(*ast.Ident); !ok || ident.Name != "string" {
			return false
		}
		builder := true
		ast.Inspect(decl.Body, func(n ast.Node) bool {
			if selector, ok := n.(*ast.SelectorExpr); ok && slices.Contains(runs, selector.Sel.Name) {
				builder = false
			}
			return builder
		})
		return builder
	}
	type unit struct {
		file   string
		name   string
		key    string
		holder bool
		own    map[string]bool
		names  map[string]bool
		calls  map[string]bool
	}
	var units []*unit
	methods := map[string]int{}
	for _, f := range files {
		imports := imported(f)
		dir := pathpkg.Dir(f.path)
		for _, decl := range f.ast.Decls {
			switch decl := decl.(type) {
			case *ast.FuncDecl:
				if decl.Body == nil {
					continue
				}
				name, method := funcName(decl)
				key := dir + "\x00" + name
				if method {
					key = "\x00" + decl.Name.Name
					methods[decl.Name.Name]++
				}
				units = append(units, &unit{file: f.path, name: name, key: key, holder: builds(decl),
					own: literalWrites(decl), names: usedNames(dir, imports, decl.Body), calls: calledNames(dir, imports, decl)})
			case *ast.GenDecl:
				for _, spec := range decl.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok {
						continue
					}
					for _, ident := range value.Names {
						units = append(units, &unit{file: f.path, name: ident.Name, key: dir + "\x00" + ident.Name, holder: true,
							own: literalWrites(value), names: usedNames(dir, imports, value)})
					}
				}
			}
		}
	}
	held := map[string]map[string]bool{}
	for changed := true; changed; {
		changed = false
		for _, u := range units {
			if !u.holder {
				continue
			}
			tables := held[u.key]
			if tables == nil {
				tables = map[string]bool{}
			}
			before := len(tables)
			for table := range u.own {
				tables[table] = true
			}
			for name := range u.names {
				for table := range held[name] {
					tables[table] = true
				}
			}
			held[u.key] = tables
			changed = changed || len(tables) != before
		}
	}
	// A function owes when it names store.OweCloseInputs, a function that owes, or a method that owes
	// and whose name no other method has. via holds the name through which each one owes.
	unique := func(key string) bool {
		return !strings.HasPrefix(key, "\x00") || methods[strings.TrimPrefix(key, "\x00")] == 1
	}
	functions := map[string]bool{}
	for _, u := range units {
		if !u.holder {
			functions[u.key] = true
		}
	}
	via := map[string]string{"store\x00OweCloseInputs": ""}
	for changed := true; changed; {
		changed = false
		for _, u := range units {
			if _, owes := via[u.key]; owes || u.holder || !unique(u.key) {
				continue
			}
			for _, name := range slices.Sorted(mapKeys(u.calls)) {
				if _, owes := via[name]; owes && name != u.key {
					via[u.key], changed = name, true
					break
				}
			}
		}
	}
	chain := func(key string) string {
		var hops []string
		for name := via[key]; name != "" && len(hops) < 8; name = via[name] {
			hops = append(hops, strings.ReplaceAll(strings.TrimPrefix(name, "\x00"), "\x00", "."))
		}
		return strings.Join(hops, " -> ")
	}
	// A function that does not owe is covered when it has callers and each of them owes or is covered:
	// its write runs only where a caller owes. A method whose name another method has, and a function
	// that only a holder names, have no callers here.
	callers := map[string][]string{}
	for _, u := range units {
		if u.holder {
			continue
		}
		for name := range u.calls {
			if name != u.key && functions[name] && unique(name) {
				callers[name] = append(callers[name], u.key)
			}
		}
	}
	covered := map[string]bool{}
	for key := range via {
		covered[key] = true
	}
	for changed := true; changed; {
		changed = false
		for key, from := range callers {
			if covered[key] {
				continue
			}
			every := true
			for _, caller := range from {
				every = every && covered[caller]
			}
			if every {
				covered[key], changed = true, true
			}
		}
	}
	sites := map[string]closeInputSite{}
	for _, u := range units {
		if u.holder {
			continue
		}
		tables := map[string]bool{}
		for table := range u.own {
			tables[table] = true
		}
		for name := range u.names {
			for table := range held[name] {
				tables[table] = true
			}
		}
		site := closeInputSite{}
		through := ""
		for _, name := range slices.Sorted(mapKeys(u.calls)) {
			if _, owes := via[name]; owes && name != u.key {
				through = name
				break
			}
		}
		if through != "" {
			hops := []string{strings.ReplaceAll(strings.TrimPrefix(through, "\x00"), "\x00", ".")}
			if rest := chain(through); rest != "" {
				hops = append(hops, rest)
			}
			site = closeInputSite{owes: true, why: "calls " + strings.Join(hops, " -> ")}
		} else if covered[u.key] && unique(u.key) {
			var names []string
			for _, caller := range slices.Sorted(slices.Values(callers[u.key])) {
				names = append(names, strings.ReplaceAll(strings.TrimPrefix(caller, "\x00"), "\x00", "."))
			}
			site = closeInputSite{owes: true, why: "each caller owes: " + strings.Join(slices.Compact(names), ", ")}
		}
		for table := range tables {
			sites[table+" "+u.file+":"+u.name] = site
		}
	}
	return sites
}

// closeInputSite says whether a write of a close check input owes a close-inputs mark, and how: the
// functions through which it calls store.OweCloseInputs, or the callers that each owe.
type closeInputSite struct {
	owes bool
	why  string
}

// closeInputsModule is the import path of the directory that closeInputWriteSites scans.
const closeInputsModule = "github.com/sjawhar/envoy/internal/dispatch"

// usedNames returns the names node uses, each as closeInputWriteSites keys them: an identifier as a
// name of package dir, a selector on an imported package as a name of that package, and any other
// selector as a method or field name of no package.
func usedNames(dir string, imports map[string]string, node ast.Node) map[string]bool {
	names := map[string]bool{}
	ast.Inspect(node, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.SelectorExpr:
			if x, ok := n.X.(*ast.Ident); ok {
				if other, ok := imports[x.Name]; ok {
					if other != "" {
						names[other+"\x00"+n.Sel.Name] = true
					}
					return false
				}
			}
			names["\x00"+n.Sel.Name] = true
			for name := range usedNames(dir, imports, n.X) {
				names[name] = true
			}
			return false
		case *ast.Ident:
			names[dir+"\x00"+n.Name] = true
		}
		return true
	})
	return names
}

// calledNames returns the functions that decl calls, each as closeInputWriteSites keys them: a call
// of a name of package dir that no parameter, result or local variable of decl takes, a call through
// an import of a package of this scan, and a method call on any other value, named by its method.
// A call through an import of another module calls no function of the scan. A function named as a
// value and not called, as a handler in a table, is no call.
func calledNames(dir string, imports map[string]string, decl *ast.FuncDecl) map[string]bool {
	locals := map[string]bool{}
	declare := func(fields *ast.FieldList) {
		if fields == nil {
			return
		}
		for _, field := range fields.List {
			for _, name := range field.Names {
				locals[name.Name] = true
			}
		}
	}
	declare(decl.Recv)
	declare(decl.Type.Params)
	declare(decl.Type.Results)
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			if n.Tok == token.DEFINE {
				for _, left := range n.Lhs {
					if ident, ok := left.(*ast.Ident); ok {
						locals[ident.Name] = true
					}
				}
			}
		case *ast.ValueSpec:
			for _, name := range n.Names {
				locals[name.Name] = true
			}
		case *ast.RangeStmt:
			for _, bound := range []ast.Expr{n.Key, n.Value} {
				if ident, ok := bound.(*ast.Ident); ok {
					locals[ident.Name] = true
				}
			}
		case *ast.FuncLit:
			declare(n.Type.Params)
			declare(n.Type.Results)
		}
		return true
	})
	names := map[string]bool{}
	ast.Inspect(decl.Body, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		fun := call.Fun
		for {
			switch inner := fun.(type) {
			case *ast.ParenExpr:
				fun = inner.X
				continue
			case *ast.IndexExpr:
				fun = inner.X
				continue
			case *ast.IndexListExpr:
				fun = inner.X
				continue
			}
			break
		}
		switch fun := fun.(type) {
		case *ast.Ident:
			if !locals[fun.Name] {
				names[dir+"\x00"+fun.Name] = true
			}
		case *ast.SelectorExpr:
			if x, ok := fun.X.(*ast.Ident); ok && !locals[x.Name] {
				if other, imported := imports[x.Name]; imported {
					if other != "" {
						names[other+"\x00"+fun.Sel.Name] = true
					}
					return true
				}
			}
			names["\x00"+fun.Sel.Name] = true
		}
		return true
	})
	return names
}

// closeInputWriteReasons names each write of a close check input that calls no
// store.OweCloseInputs, and why no refused close needs a wake from it.
var closeInputWriteReasons = map[string]string{
	"applied_deliveries cievents/apply.go:ClaimEffect":                                   "claims a handler's effect for applyHandlers; where the claim covers a receipt (ci_receipt_uncovered), applyHandlers marks the head changed, and the Applied result flows into cievents.MarkOwed in the applying transaction",
	"applied_deliveries delivery/applied_deliveries.go:claimEffect":                      "claims a delivery effect (pull_request_head, attribution_event, pull_request, run, run_jobs, deployed_event, deploy_recorded, github_authority, merge_window); ci_receipt_uncovered reads only effects named ci_<kind>, which the CI intake claims",
	"artifact_reviews docs/approval_review.go:FillReviewContentHashes":                   "a boot repair that sets only content_sha256 of old reviews; the close reads a review's version, state and event",
	"artifact_reviews docs/approval_review.go:queueReview":                               "appends the verdict event on the document's own issue (documentOwnerEvent with artifact.IssueKey), the one issue whose close reads the document's reviews; the event moves that issue's revision",
	"artifact_version_forms store/task_run_starts_job.go:writeTaskRunStartsForms":        "fills only task_run_starts of a version's form row, where it is null, and deletes the empty rows it held; the close reads a version's text, size and kind (versions.TextOf), which stay",
	"artifact_version_forms versions/pass.go:writeDocument":                              "turns whole versions into deltas and moves delta bases; each version keeps its row and its text, which is what the close reads",
	"artifact_versions files/backfill.go:RestoreRows":                                    "moves a file version's bytes back from the object store into its row; the close reads a document's text and version rows, which stay",
	"artifact_versions files/backfill.go:moveRow":                                        "moves a file version's bytes from its row into the object store; the close reads a document's text and version rows, which stay",
	"artifact_versions versions/pass.go:writeDocument":                                   "turns whole versions into deltas and moves delta bases; each version keeps its row and its text, which is what the close reads",
	"artifacts api/documents/artifact_rename.go:Server.renameArtifactTo":                 "sets only artifacts.name; the close finds its Verification document by issue, role or slug (RoleDocumentFrom)",
	"artifacts events/broker.go:Broker.queueAppend":                                      "sets only the owner row's last_seq for the event it appends; an issue event moves that issue's revision itself",
	"artifacts events/broker.go:OwnerAppender.queueRun":                                  "sets only the owner row's last_seq for the events it appends; an issue event moves that issue's revision itself",
	"ci_check_runs cievents/record.go:RecordParkedRead":                                  "records a parked repair answer's read for parkOn, which adds the head to the Applied result with evidenceChanged; the result flows into cievents.MarkOwed in the applying transaction",
	"ci_check_runs cievents/runs.go:applyCheckRun":                                       "a handler of the CI intake: its Applied result flows into cievents.MarkOwed in the applying transaction (CIIntake.commit, Replayer.Batch), which owes the closes that read the head",
	"ci_check_suites cievents/record.go:RecordParkedRead":                                "records a parked repair answer's read for parkOn, which adds the head to the Applied result with evidenceChanged; the result flows into cievents.MarkOwed in the applying transaction",
	"ci_check_suites cievents/suites.go:applyCheckSuite":                                 "a handler of the CI intake: its Applied result flows into cievents.MarkOwed in the applying transaction (CIIntake.commit, Replayer.Batch), which owes the closes that read the head",
	"ci_commit_statuses cievents/record.go:RecordParkedRead":                             "records a parked repair answer's read for parkOn, which adds the head to the Applied result with evidenceChanged; the result flows into cievents.MarkOwed in the applying transaction",
	"ci_commit_statuses cievents/statuses.go:applyStatus":                                "a handler of the CI intake: its Applied result flows into cievents.MarkOwed in the applying transaction (CIIntake.commit, Replayer.Batch), which owes the closes that read the head",
	"ci_lane_controls cievents/lanestart.go:applyLaneControl":                            "a handler of the CI intake: its Applied result flows into cievents.MarkOwed in the applying transaction (CIIntake.commit, Replayer.Batch), which owes the closes that read the head; a lane change owes every refused close (Applied lane)",
	"ci_lane_controls cievents/serving.go:RecordFullBackfill":                            "records the full backfill; ci_lane_serving also needs serving, which SetServing sets after the backfill and owes every refused close, and a second record leaves the view as it was",
	"ci_lane_covers cievents/lanestart.go:applyLaneStartCover":                           "a handler of the CI intake: its Applied result flows into cievents.MarkOwed in the applying transaction (CIIntake.commit, Replayer.Batch), which owes the closes that read the head",
	"ci_lane_head_holds cievents/lanestart.go:holdReplacedHead":                          "a handler of the CI intake: its Applied result flows into cievents.MarkOwed in the applying transaction (CIIntake.commit, Replayer.Batch), which owes the closes that read the head",
	"ci_receipt_debts cievents/repair_loss.go:RepairStep.skipLossReceipt":                "sets only recovery_checked, which ci_receipt_uncovered and the close do not read",
	"ci_receipt_debts cievents/repair_receipts.go:RepairStep.claimExpiredReceipt":        "sets only claimed_through, which ci_receipt_uncovered and the close do not read; the answer it asks for arrives through the intake, which owes",
	"ci_receipt_debts cievents/repair_receipts.go:RepairStep.readExpiredReceipt":         "releases only claimed_through, which ci_receipt_uncovered and the close do not read",
	"ci_receipt_debts cievents/repair_receipts.go:applyReceipt":                          "a handler of the CI intake: its Applied result flows into cievents.MarkOwed in the applying transaction (CIIntake.commit, Replayer.Batch), which owes the closes that read the head",
	"ci_receipt_debts cievents/repair_receipts.go:finishReceipt":                         "answers a receipt for the intake and marks the head changed in the Applied result, which flows into cievents.MarkOwed in the applying transaction",
	"ci_workflow_jobs cievents/jobs.go:applyWorkflowJob":                                 "a handler of the CI intake: its Applied result flows into cievents.MarkOwed in the applying transaction (CIIntake.commit, Replayer.Batch), which owes the closes that read the head",
	"ci_workflow_runs cievents/record.go:RecordParkedRead":                               "records a parked repair answer's read for parkOn, which adds the head to the Applied result with evidenceChanged; the result flows into cievents.MarkOwed in the applying transaction",
	"ci_workflow_runs cievents/workflow_runs.go:applyWorkflowRun":                        "a handler of the CI intake: its Applied result flows into cievents.MarkOwed in the applying transaction (CIIntake.commit, Replayer.Batch), which owes the closes that read the head",
	"deploys delivery/deploy_fan_out.go:fanOutBatch":                                     "sets only fanned_out_at and fan_out_cursor, which the close does not read (delivery.CurrentDeploysSQL); the deploy's record owed the refused closes when it was written",
	"doc_updates docs/compaction.go:PgVersioned.writeCompaction":                         "folds a document's updates into one that holds the same content (compaction refuses a fold that differs, documentContent.differsFrom)",
	"document_indexed_versions refs/blocks.go:BlockIndexing.Queue":                       "queued only by the steps that owe the document's refused closes in the same batch: docs planBlockIndex's indexBlocks and the settlement's QuestionCitations write (settlement_version.go)",
	"issues api/core/issue_claim.go:writeIssueClaim":                                     "sets only the claim columns of the issue; the close reads an issue's key, project, priority, repository and parent (delivery.CloseFactsStatement), and each caller appends an event on the issue",
	"issues api/core/issue_patch.go:writeReopenedAbove":                                  "reopens closed issues above a reopened one: a closed issue holds no refused close (oweCloseInputsStatement reads open issues), and each reopened issue gets an event of its own",
	"issues api/issues/issue_claim.go:queueIssueClaim":                                   "sets only the claim columns of the issue; the close reads an issue's key, project, priority, repository and parent (delivery.CloseFactsStatement), and the claim appends an event on the issue",
	"issues boardrank/allocate.go:WriteRun":                                              "sets only rank, which the close does not read",
	"issues docs/task_progress.go:Service.publishTaskProgress":                           "sets only tasks_done, tasks_total and tasks_version, which the close does not read",
	"issues events/broker.go:Broker.queueAppend":                                         "sets only the owner row's last_seq for the event it appends; an issue event moves that issue's revision itself",
	"issues events/broker.go:OwnerAppender.queueRun":                                     "sets only the owner row's last_seq for the events it appends; an issue event moves that issue's revision itself",
	"projects access/store.go:SetOwner":                                                  "sets only projects.owner; the close reads a project's key, gated steps and default repository",
	"projects access/store.go:writeVisibility":                                           "sets only projects.visibility; the close reads a project's key, gated steps and default repository",
	"projects api/access/project_default_assignee.go:Server.writeProjectDefaultAssignee": "sets only projects.default_assignee; the close reads a project's key, gated steps and default repository",
	"projects api/access/project_proven_sessions.go:Server.writeProjectProvenSessions":   "sets only projects.proven_sessions; the close reads a project's key, gated steps and default repository",
	"projects events/broker.go:Broker.queueAppend":                                       "sets only the owner row's last_seq for the event it appends; the close reads a project's key, gated steps and default repository",
	"projects events/broker.go:OwnerAppender.queueRun":                                   "sets only the owner row's last_seq for the events it appends; the close reads a project's key, gated steps and default repository",
	"pull_request_heads cireconcile/pass.go:Reconciler.advanceExpiry":                    "sets only the reconcile's read stamps (ci_read_sha, ci_read_version, ci_head_version, ci_record_expires_at), which the close does not read (delivery headsAttributedQuery); the CI it reads arrives through the intake, which owes",
	"pull_request_heads cireconcile/pass.go:Reconciler.clearExpiry":                      "sets only the reconcile's read stamps (ci_read_sha, ci_read_version, ci_head_version, ci_record_expires_at), which the close does not read (delivery headsAttributedQuery); the CI it reads arrives through the intake, which owes",
	"pull_request_heads cireconcile/pass.go:Reconciler.keepExpiry":                       "sets only the reconcile's read stamps (ci_read_sha, ci_read_version, ci_head_version, ci_record_expires_at), which the close does not read (delivery headsAttributedQuery); the CI it reads arrives through the intake, which owes",
	"pull_request_heads cireconcile/pass.go:Reconciler.leaveExpired":                     "sets only the reconcile's read stamps (ci_read_sha, ci_read_version, ci_head_version, ci_record_expires_at), which the close does not read (delivery headsAttributedQuery); the CI it reads arrives through the intake, which owes",
	"pull_request_heads cireconcile/pass.go:Reconciler.leaveForLater":                    "sets only the reconcile's read stamps (ci_read_sha, ci_read_version, ci_head_version, ci_record_expires_at), which the close does not read (delivery headsAttributedQuery); the CI it reads arrives through the intake, which owes",
	"pull_request_heads cireconcile/pass.go:Reconciler.markDueWithoutBucket":             "sets only the reconcile's read stamps (ci_read_sha, ci_read_version, ci_head_version, ci_record_expires_at), which the close does not read (delivery headsAttributedQuery); the CI it reads arrives through the intake, which owes",
	"pull_request_heads cireconcile/pass.go:Reconciler.stampRead":                        "sets only the reconcile's read stamps (ci_read_sha, ci_read_version, ci_head_version, ci_record_expires_at), which the close does not read (delivery headsAttributedQuery); the CI it reads arrives through the intake, which owes",
	"pull_request_heads delivery/ci_read_whole.go:RequestCIWholeReads":                   "asks a whole read of a head's CI (ci_read_whole_sha, ci_read_whole_asks): an open ask only holds a close, and its answer clears the ask through ClearCIWholeRead, which owes",
}
