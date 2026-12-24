package capabilitycensus

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"

	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"
	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/analysis/analysistest"
	analysischecker "golang.org/x/tools/go/analysis/checker"
	"golang.org/x/tools/go/packages"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/testcheckout"
)

func TestControllerAdmittedRoutesCannotRewriteTheirBinding(t *testing.T) {
	const route = `PUT /api/v2/controller-binding/route: `
	const authority = `PATCH /api/v2/controller-binding/authority: `
	const begun = "\ttx := store.Begin(r.Context())\n\t_ = tx.Commit(r.Context())"
	const refreshed = "\ttx := store.Begin(r.Context())\n\t_ = refreshSettings(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"
	const settings = "update project_settings set enabled = true where project_key = 'project'"
	const helpers = "func alternateRows() []authorityRule { return nil }"
	const sent = "\treturn tx.Exec(ctx, `" + settings + "`)"
	importing := func(names ...string) [2]string {
		lines := "\t\"net/http\"\n"
		for _, name := range names {
			lines += "\t\"" + name + "\"\n"
		}
		return [2]string{"\t\"net/http\"\n", lines}
	}
	unread := func(why string) []string {
		return []string{`api\.refreshSettings ` + why + `.*, so the census cannot tell whether it writes project_controllers`}
	}
	reaches := func(writer string) []string {
		pattern := `the controller rule admits it, and the walk from its handler and its layers, every stop entered, reaches ` + writer
		return []string{route + pattern, authority + pattern}
	}
	for _, test := range []struct {
		name    string
		edits   map[string][][2]string
		want    []string
		refuse  []string
		unheld  bool
		cleared []string
	}{
		{name: "binding writer is not controller admitted"},
		{name: "site stop not held", unheld: true, edits: map[string][][2]string{"controller.go": {
			{begun, "\ttx := store.Begin(r.Context())\n\t_ = storeProjectController(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
		}}},
		{name: "binding read and unrelated write", edits: map[string][][2]string{"controller.go": {
			{begun, "\ttx := store.Begin(r.Context())\n\t_ = readController(r.Context(), tx)\n\t_ = refreshSettings(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
		}}},
		{name: "direct binding writer", want: reaches(`api\.storeProjectController, which at \S+ sends a statement that writes project_controllers`),
			edits: map[string][][2]string{"controller.go": {
				{begun, "\ttx := store.Begin(r.Context())\n\t_ = storeProjectController(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
			}}},
		{name: "binding writer behind an interface", want: reaches(`api\.storeProjectController, which`), edits: map[string][][2]string{"controller.go": {
			{begun, "\ttx := store.Begin(r.Context())\n\t_ = bindings.bind(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
			{helpers, helpers + "\n\ntype bindingStore interface{ bind(context.Context, queryer) error }\n\ntype pgBinding struct{}\n\n" +
				"func (pgBinding) bind(ctx context.Context, q queryer) error { return storeProjectController(ctx, q) }\n\nvar bindings bindingStore = pgBinding{}"},
		}}},
		{name: "earlier commit step", want: reaches(`api\.refreshSettings, which at \S+ sends a statement that writes project_controllers`), edits: map[string][][2]string{
			"routes.go": {{"return route.Handler", "next := route.Handler; return func(w http.ResponseWriter, r *http.Request) { next(w, s.withEarlierCommit(r)) }"}},
			"controller.go": {
				{begun, "\tctx := store.WithBeforeRequestWriteCommit(r.Context(), recheckController)\n\ttx := store.Begin(ctx)\n\t_ = tx.Commit(ctx)"},
				{settings, "update public.project_controllers set session = 'replacement' where project_key = 'project'"},
			},
		}},
		{name: "commit step held in a variable", want: reaches(`api\.refreshSettings, which`), edits: map[string][][2]string{"controller.go": {
			{begun, "\tstep := refreshSettings\n\tctx := store.WithBeforeRequestWriteCommit(r.Context(), step)\n\ttx := store.Begin(ctx)\n\t_ = tx.Commit(ctx)"},
			{settings, "update project_controllers set session = 'replacement' where project_key = 'project'"},
		}}},
		{name: "commit step held in a field", want: reaches(`api\.refreshSettings, which`), edits: map[string][][2]string{"controller.go": {
			{begun, "\theld := commitSteps{before: refreshSettings}\n\tctx := store.WithBeforeRequestWriteCommit(r.Context(), held.before)\n\ttx := store.Begin(ctx)\n\t_ = tx.Commit(ctx)"},
			{settings, "update project_controllers set session = 'replacement' where project_key = 'project'"},
			{helpers, helpers + "\n\ntype commitSteps struct{ before store.BeforeCommit }"},
		}}},
		{name: "closure called through a func-typed field", want: []string{`the function literal #1 in controller\.go of package api reaches api\.storeProjectController, which writes ` +
			`project_controllers, and it is a function literal whose value is taken`}, edits: map[string][][2]string{"controller.go": {
			{begun, "\ttx := store.Begin(r.Context())\n\t_ = controllerBinder.bind(r.Context(), tx)\n\t_ = tx.Commit(r.Context())"},
			{helpers, helpers + "\n\ntype binder struct{ bind func(context.Context, queryer) error }\n\n" +
				"var controllerBinder = binder{bind: func(ctx context.Context, q queryer) error { return storeProjectController(ctx, q) }}"},
		}}},
		{name: "binding writer taken as a value", want: []string{`api\.storeProjectController writes project_controllers, and its value is taken here`},
			edits: map[string][][2]string{"controller.go": {
				{helpers, helpers + "\n\nvar laterBinding = storeProjectController"},
			}}},
		{name: "binding writer outside the list", want: []string{`api\.rogueBinding at \S+ sends a statement that writes project_controllers, and ` +
			`Census\.ControllerBinding\.Writers does not name it`}, edits: map[string][][2]string{"controller.go": {
			{helpers, helpers + "\n\nfunc rogueBinding(ctx context.Context, q queryer) error {\n\treturn q.Exec(ctx, `delete from project_controllers where project_key = 'other'`)\n}"},
		}}},
		{name: "unreadable statement with no entry", want: []string{`api\.unreadBinding sends a statement whose SQL the census cannot read.*, so the census cannot ` +
			`tell whether it writes project_controllers`}, edits: map[string][][2]string{"controller.go": {
			{helpers, helpers + "\n\nfunc unreadBinding(ctx context.Context, q queryer) error {\n\treturn q.Exec(ctx, os.Getenv(\"BINDING_SQL\"))\n}"},
			{"\t\"net/http\"\n", "\t\"net/http\"\n\t\"os\"\n"},
		}}},
		{name: "new binding writer", want: reaches(`api\.refreshSettings, which at \S+ sends a statement that writes project_controllers`),
			edits: map[string][][2]string{"controller.go": {
				{begun, refreshed},
				{settings, "delete from project_controllers where project_key = 'project'"},
			}}},
		{name: "unread authority alternatives", want: []string{authority + `the census cannot read whether the controller rule admits it, since its Authorities ` +
			`is no composite literal`}, edits: map[string][][2]string{"routes.go": {
			{"Authorities: []authorityRule{fieldController}", "Authorities: alternateRows()"},
		}}},
		{name: "authority a function assigns", want: []string{authority + `the census cannot read whether the controller rule admits it, since it takes them ` +
			`from fieldController, which a function assigns`}, edits: map[string][][2]string{"routes.go": {
			{"var fieldController = authorityRule{Alternative: controllerRule}",
				"var fieldController = authorityRule{}\n\nfunc admitByController() { fieldController.Alternative = controllerRule }"},
		}}},
		{name: "project delete cascades to the binding", want: reaches(`api\.refreshSettings, which at \S+ sends a statement that writes projects, whose ` +
			`foreign key action writes project_controllers`), edits: map[string][][2]string{"controller.go": {
			{begun, refreshed},
			{settings, "delete from projects where key = 'project'"},
		}}},
		{name: "project merge deletes and cascades to the binding", want: reaches(`api\.refreshSettings, which at \S+ sends a statement that writes projects, ` +
			`whose foreign key action writes project_controllers`), edits: map[string][][2]string{"controller.go": {
			{begun, refreshed},
			{settings, "merge into projects p using (select 'project' as key) s on p.key = s.key when matched then delete"},
		}}},
		{name: "project update", edits: map[string][][2]string{"controller.go": {
			{begun, refreshed},
			{settings, "update projects set name = 'renamed' where key = 'project'"},
		}}},
		{name: "lock and notify beside an unrelated write", edits: map[string][][2]string{"controller.go": {
			{begun, refreshed},
			{settings, "with locked as (select pg_advisory_xact_lock_shared(1, 2)) update project_settings set enabled = true from locked " +
				"where project_key = pg_notify('settings', 'project')::text"},
		}}},
		{name: "a left join beside an unrelated write", edits: map[string][][2]string{"controller.go": {
			{begun, refreshed},
			{settings, "update project_settings set enabled = true from (select 1 as one) one left join (select 1 as other) other on true where project_key = 'project'"},
		}}},
		{name: "a line comment in a constant statement", edits: map[string][][2]string{"controller.go": {
			{begun, refreshed},
			{settings, "update project_settings set enabled = true -- the settings row\n\twhere project_key = 'project'"},
		}}},
		{name: "a function of the migrations the proof clears", cleared: []string{"note_count"}, edits: map[string][][2]string{"controller.go": {
			{begun, refreshed},
			{settings, "update project_settings set enabled = note_count('project') > 0 where project_key = 'project'"},
		}}},
		{name: "binding writer through a run-time table name", want: reaches(`api\.refreshSettings, which`), edits: map[string][][2]string{"controller.go": {
			{begun, refreshed},
			{"`update project_settings set enabled = true where project_key = 'project'`", "\"update \" + bindingTable() + \" set session = 'replacement' where project_key = 'project'\""},
			{helpers, helpers + "\n\nfunc bindingTable() string { return \"project_controllers\" }"},
		}}},
		{name: "binding writer through a SQL function", want: reaches(`api\.refreshSettings, which at \S+ sends a statement that calls replace_project_controller`),
			edits: map[string][][2]string{"controller.go": {
				{begun, refreshed},
				{settings, "select replace_project_controller('project', 'replacement')"},
			}}},
		{name: "binding writer by copy", want: reaches(`api\.refreshSettings, which at \S+ sends a statement that writes project_controllers`),
			edits: map[string][][2]string{"controller.go": {
				{begun, refreshed},
				{settings, "copy project_controllers (project_key, session) from stdin"},
			}}},
		{name: "a clause folded from constant branches", edits: map[string][][2]string{"controller.go": {
			{begun, refreshed},
			{sent, "\tq := \"update project_settings set enabled = true\"\n\tif ctx.Err() == nil {\n\t\tq += \" where project_key = 'project'\"\n\t}\n" +
				"\treturn tx.Exec(ctx, q)"},
		}}},
		{name: "a clause folded from constant branches that writes the binding",
			want: reaches(`api\.refreshSettings, which at \S+ sends a statement that writes project_controllers`), edits: map[string][][2]string{"controller.go": {
				{begun, refreshed},
				{sent, "\tq := \"delete from project_settings\"\n\tif ctx.Err() != nil {\n\t\tq += \"; delete from project_controllers\"\n\t}\n" +
					"\treturn tx.Exec(ctx, q)"},
			}}},
		{name: "constant pieces joined after appends in branches", edits: map[string][][2]string{"controller.go": {
			{begun, refreshed},
			{sent, "\tset := []string{\"enabled = true\"}\n\tif ctx.Err() == nil {\n\t\tset = append(set, \"paused = false\")\n\t}\n" +
				"\treturn tx.Exec(ctx, \"update project_settings set \"+strings.Join(set, \", \")+\" where project_key = 'project'\")"},
			importing("strings"),
		}}},
		{name: "numbers built at run time", edits: map[string][][2]string{"controller.go": {
			{begun, refreshed},
			{sent, "\tn := len(os.Args)\n\treturn tx.Exec(ctx, \"update project_settings set enabled = true, revision = \"+strconv.Itoa(n)+\", seen = \"+" +
				"strconv.FormatInt(int64(n), 10)+fmt.Sprintf(\" where project_key = 'project' and version < %d\", n))"},
			importing("fmt", "os", "strconv"),
		}}},
		{name: "a number in a base whose digits are letters", want: unread(`sends a statement whose SQL the census cannot read, built from the call strconv\.FormatInt`),
			edits: map[string][][2]string{"controller.go": {
				{begun, refreshed},
				{sent, "\treturn tx.Exec(ctx, \"update project_settings set enabled = true where project_key = \"+strconv.FormatInt(int64(len(os.Args)), 36))"},
				importing("os", "strconv"),
			}}},
		{name: "a number after a minus", want: unread(`sends a statement whose text its code builds at run time, where a number follows a minus`),
			edits: map[string][][2]string{"controller.go": {
				{begun, refreshed},
				{sent, "\treturn tx.Exec(ctx, \"update project_settings set revision = revision -\"+strconv.Itoa(len(os.Args))+\" where project_key = 'project'\")"},
				importing("os", "strconv"),
			}}},
		{name: "an identifier built at run time where the statement reads", edits: map[string][][2]string{"controller.go": {
			{begun, refreshed},
			{sent, "\treturn tx.Exec(ctx, \"update project_settings set enabled = true where project_key in (select project_key from \"+" +
				"pgx.Identifier{\"public\", os.Getenv(\"T\")}.Sanitize()+\")\")"},
			importing("os"),
		}}},
		{name: "an identifier built at run time where the statement writes",
			want: unread(`sends a statement that writes project_controllers where the name its code builds at run time is project_controllers`),
			edits: map[string][][2]string{"controller.go": {
				{begun, refreshed},
				{sent, "\treturn tx.Exec(ctx, \"delete from \"+pgx.Identifier{os.Getenv(\"T\")}.Sanitize()+\" where project_key = 'project'\")"},
				importing("os"),
			}}},
		{name: "a drop of the binding", want: reaches(`api\.refreshSettings, which at \S+ sends a statement that drops project_controllers`),
			edits: map[string][][2]string{"controller.go": {
				{begun, refreshed},
				{settings, "drop table project_controllers"},
			}}},
		{name: "a string from data spliced into the text", want: unread(`sends a statement whose SQL the census cannot read, built from the call os\.Getenv`),
			edits: map[string][][2]string{"controller.go": {
				{begun, refreshed},
				{sent, "\treturn tx.Exec(ctx, \"update project_settings set enabled = true where project_key = '\"+os.Getenv(\"P\")+\"'\")"},
				importing("os"),
			}}},
		{name: "a do block", want: unread(`sends a statement that runs a do block`), edits: map[string][][2]string{"controller.go": {
			{begun, refreshed},
			{settings, "do $$ begin delete from project_controllers; end $$"},
		}}},
		{name: "an executor the route hands a readable read while another function hands it an unreadable statement",
			want:   []string{`api\.otherSupplier sends a statement whose SQL the census cannot read, built from the call os\.Getenv`},
			refuse: []string{`the controller rule admits it`, `store\.QueryRow`, `api\.refreshSettings`},
			edits: map[string][][2]string{"controller.go": {
				{begun, refreshed},
				{sent, "\treturn store.QueryRow(ctx, tx, `select enabled from project_settings where project_key = 'project'`)"},
				{helpers, helpers + "\n\nfunc otherSupplier(ctx context.Context, tx pgx.Tx) error {\n\treturn store.QueryRow(ctx, tx, os.Getenv(\"SQL\"))\n}"},
				importing("os"),
			}}},
		{name: "an executor the route hands an unreadable statement",
			want: reaches(`api\.refreshSettings, which at \S+ sends a statement whose SQL the census cannot read`), edits: map[string][][2]string{"controller.go": {
				{begun, refreshed},
				{sent, "\treturn store.QueryRow(ctx, tx, os.Getenv(\"SQL\"))"},
				importing("os"),
			}}},
		{name: "an executor whose value is taken where no call supplies its statement",
			want: []string{`store\.QueryRow sends a statement that is its parameter, which no call the census reads supplies, and its value is taken here`},
			edits: map[string][][2]string{"controller.go": {
				{helpers, helpers + "\n\nvar laterQuery = store.QueryRow"},
			}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			dir := copiedTree(t, filepath.Join(analysistest.TestData(), "controllerbinding"))
			for file, edits := range test.edits {
				path := filepath.Join(dir, "src", filepath.FromSlash(apiTree), file)
				source, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				for _, edit := range edits {
					if strings.Count(string(source), edit[0]) != 1 {
						t.Fatalf("%s: mutation must replace exactly one site: %q", file, edit[0])
					}
					source = []byte(strings.Replace(string(source), edit[0], edit[1], 1))
				}
				if err := os.WriteFile(path, source, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			census := Census{ResultOnly: Stops.ResultOnly, ControllerBinding: ControllerBinding{Writers: []string{"api.storeProjectController"},
				Cascades: []BindingCascade{{Table: "projects", Delete: true}}, Cleared: test.cleared}}
			if !test.unheld {
				census.Sites = map[string]map[string]SiteStop{controllerStop: {controllerStopCode: {Count: 1, Reason: "no route the controller rule admits writes the binding"}}}
			}
			found := slices.DeleteFunc(bindingReported(t, dir, newAnalyzer(census)), func(line string) bool {
				return !strings.Contains(line, "capabilitycensus: stop: controller-binding: ")
			})
			if len(test.want) == 0 {
				if len(found) != 0 {
					t.Fatalf("the controller binding guard failed a safe tree:\n%s", strings.Join(found, "\n"))
				}
				return
			}
			for _, want := range test.want {
				if !slices.ContainsFunc(found, regexp.MustCompile(want).MatchString) {
					t.Errorf("the guard reported no line matching %q after %s; findings:\n%s", want, test.name, strings.Join(found, "\n"))
				}
			}
			for _, refused := range test.refuse {
				if slices.ContainsFunc(found, regexp.MustCompile(refused).MatchString) {
					t.Errorf("the guard reported a line matching %q after %s; findings:\n%s", refused, test.name, strings.Join(found, "\n"))
				}
			}
		})
	}
}

var bindingTree struct {
	once     sync.Once
	fset     *token.FileSet
	roots    []*packages.Package
	standard map[string]*packages.Package
	err      error
}

const bindingImports = "github.com/sjawhar/envoy/internal/dispatch/rowimports"

func bindingReported(t *testing.T, dir string, analyzer *analysis.Analyzer) []string {
	t.Helper()
	base := filepath.Join(analysistest.TestData(), "controllerbinding")
	within := func(path string) bool { return strings.HasPrefix(path, base+string(filepath.Separator)) }
	bindingTree.once.Do(func() {
		bindingTree.fset = token.NewFileSet()
		var loaded []*packages.Package
		loaded, bindingTree.err = packages.Load(&packages.Config{Mode: packages.LoadAllSyntax | packages.NeedModule, Dir: base, Tests: true,
			Fset: bindingTree.fset, Env: append(os.Environ(), "GOPATH="+base, "GO111MODULE=off", "GOWORK=off")}, apiTree, bindingImports)
		bindingTree.standard = map[string]*packages.Package{}
		packages.Visit(loaded, nil, func(each *packages.Package) {
			if !slices.ContainsFunc(each.CompiledGoFiles, within) && !strings.Contains(each.ID, " ") && !strings.HasSuffix(each.ID, ".test") {
				bindingTree.standard[each.PkgPath] = each
			}
		})
		bindingTree.roots = slices.DeleteFunc(loaded, func(each *packages.Package) bool { return each.PkgPath == bindingImports })
	})
	if bindingTree.err != nil {
		t.Fatal(bindingTree.err)
	}
	fset := bindingTree.fset
	moved := func(paths []string) []string {
		var to []string
		for _, path := range paths {
			if within(path) {
				path = filepath.Join(dir, strings.TrimPrefix(path, base))
			}
			to = append(to, path)
		}
		return to
	}
	redone := map[*packages.Package]*packages.Package{}
	var redo func(held *packages.Package) *packages.Package
	redo = func(held *packages.Package) *packages.Package {
		if done, ok := redone[held]; ok {
			return done
		}
		owned := slices.ContainsFunc(held.CompiledGoFiles, within)
		if !owned {
			changed := false
			for _, imported := range held.Imports {
				changed = changed || redo(imported) != imported
			}
			if !changed {
				redone[held] = held
				return held
			}
		}
		if len(held.Errors) > 0 {
			t.Fatalf("the base tree's package %s does not load: %v", held.ID, held.Errors)
		}
		read := &packages.Package{ID: held.ID, Name: held.Name, PkgPath: held.PkgPath, Dir: held.Dir, GoFiles: moved(held.GoFiles),
			CompiledGoFiles: moved(held.CompiledGoFiles), OtherFiles: moved(held.OtherFiles), Imports: map[string]*packages.Package{}, Fset: fset,
			TypesSizes: held.TypesSizes, Module: held.Module, TypesInfo: &types.Info{Types: map[ast.Expr]types.TypeAndValue{}, Defs: map[*ast.Ident]types.Object{},
				Uses: map[*ast.Ident]types.Object{}, Implicits: map[ast.Node]types.Object{}, Instances: map[*ast.Ident]types.Instance{},
				Scopes: map[ast.Node]*types.Scope{}, Selections: map[*ast.SelectorExpr]*types.Selection{}, FileVersions: map[*ast.File]string{}}}
		if within(held.Dir) {
			read.Dir = moved([]string{held.Dir})[0]
		}
		for _, path := range read.CompiledGoFiles {
			syntax, err := parser.ParseFile(fset, path, nil, parser.AllErrors|parser.ParseComments)
			if err != nil {
				t.Fatal(err)
			}
			read.Syntax = append(read.Syntax, syntax)
			for _, spec := range syntax.Imports {
				name := strings.Trim(spec.Path.Value, "`\"")
				switch imported, inBase := held.Imports[name]; {
				case inBase:
					read.Imports[name] = redo(imported)
				case bindingTree.standard[name] != nil:
					read.Imports[name] = bindingTree.standard[name]
				default:
					t.Fatalf("%s imports %s, which %s does not load: import it there", held.ID, name, bindingImports)
				}
			}
		}
		config := types.Config{Sizes: held.TypesSizes, Importer: bindingImporter(read.Imports)}
		checked, err := config.Check(held.PkgPath, fset, read.Syntax, read.TypesInfo)
		if err != nil {
			t.Fatalf("type-checking %s: %v", held.ID, err)
		}
		read.Types = checked
		redone[held] = read
		return read
	}
	var roots []*packages.Package
	for _, root := range bindingTree.roots {
		roots = append(roots, redo(root))
	}
	graph, err := analysischecker.Analyze([]*analysis.Analyzer{analyzer}, roots, &analysischecker.Options{SanityCheck: true})
	if err != nil {
		t.Fatal(err)
	}
	module := filepath.Join(dir, "src", filepath.FromSlash(report.ModulePath))
	var got []string
	for _, act := range graph.Roots {
		if act.Err != nil {
			t.Fatalf("analysing %s: %v", act, act.Err)
		}
		for _, diagnostic := range act.Diagnostics {
			at := fset.Position(diagnostic.Pos)
			file, err := filepath.Rel(module, at.Filename)
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, fmt.Sprintf("%s: %s:%d: %s", strings.ReplaceAll(act.Package.ID, report.ModulePath+"/", ""), filepath.ToSlash(file), at.Line,
				diagnostic.Message))
		}
	}
	slices.Sort(got)
	return got
}

type bindingImporter map[string]*packages.Package

func (imports bindingImporter) Import(path string) (*types.Package, error) {
	if imported, ok := imports[path]; ok && imported.Types != nil {
		return imported.Types, nil
	}
	return nil, fmt.Errorf("the package imports %s, which its loaded imports do not hold", path)
}

func TestAParenthesisAfterANameThatCallsNothingIsReadAsNoCall(t *testing.T) {
	t.Parallel()
	for text, want := range map[string][]string{
		"select page.email from (select count(*) as total from people) tally left join (select email from people) page on true": nil,
		"select a from runs join (select 1 as a) s on true":                                                                     nil,
		"update heads set (repo, number) = (select $1, $2) where id = $3":                                                       nil,
		"insert into heads (repo) values ($1) on conflict (repo) do update set (repo) = row(excluded.repo)":                     nil,
		"vacuum (index_cleanup on) public.runs":                                                                                 nil,
		"analyze document_blocks (node_kind), block_refs (node_kind), comments (node_kind)":                                     nil,
		"with recursive , pull_request_heads (repo, number) as not materialized ( select repo, number from public.pull_request_heads) " +
			"select repo from pull_request_heads": nil,
		"with recursive , heads (repo) as ( select repo from pull_request_heads) select repo from heads":   nil,
		"with moved (repo) as (update heads set repo = lower(repo) returning repo) select repo from moved": nil,
		"select join(1)": {"join"},
		"select * from runs, rows_of($1) as (a int)":               {"rows_of"},
		"select * from runs r join rows_of($1) as (a int) on true": {"rows_of"},
	} {
		if got := scanSQL(text, nil).unproven; !slices.Equal(got, want) {
			t.Errorf("scanSQL(%q) reads the unproven calls %q, want %q", text, got, want)
		}
	}
}

func TestTheControllerBindingIsTheMigrations(t *testing.T) {
	t.Parallel()
	for _, fault := range readBindingMigrations(t, testcheckout.In(t, filepath.Join("../../..", migrationsDir))).faults(controllerBinding) {
		t.Error(fault)
	}
}

func TestAMigrationThatWritesTheBindingFailsTheBinding(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, migration string
		want            []string
	}{
		{name: "trigger", migration: "create function rebind_controller() returns trigger language plpgsql as $$ begin " +
			"update project_controllers set session = null where project_key = new.project_key; return new; end $$;\n" +
			"create trigger rebind after insert on project_notes for each row execute function rebind_controller();",
			want: []string{`Functions is [], and [rebind_controller]`, `Tables is [], and [project_notes]`}},
		{name: "rule", migration: "create rule rebind as on delete to project_notes do also delete from project_controllers where project_key = old.project_key;",
			want: []string{`Tables is [], and [project_notes]`}},
		{name: "function called by a function", migration: "create function clear_controller(p text) returns void language sql as $$ " +
			"delete from project_controllers where project_key = p $$;\ncreate function retire_project(p text) returns void language sql as $$ select clear_controller(p) $$;",
			want: []string{`Functions is [], and [clear_controller retire_project]`}},
		{name: "set null on update", migration: "alter table project_controllers add constraint project_controllers_session_fkey foreign key (session) " +
			"references sessions (id) on update set null;",
			want: []string{`Cascades is [{projects true []}], and [{projects true []} {sessions false [id]}]`}},
		{name: "unread body", migration: "create function rebind_any(p text) returns void language plpgsql as $$ begin execute p; end $$;",
			want: []string{`Functions is [], and [rebind_any]`}},
		{name: "a function the proof clears", migration: "create function note_count(p text) returns bigint language sql as $$ " +
			"select count(*) from project_notes where project_key = p $$;\ncreate function note_xml(q text) returns xml language sql as $$ " +
			"select query_to_xml(q, true, true, '') $$;",
			want: []string{`Cleared is [], and [note_count]`}},
		{name: "a trigger the proof cannot clear", migration: "create function stamp_note() returns trigger language plpgsql as $$ begin " +
			"perform query_to_xml('select 1', true, true, ''); return new; end $$;\n" +
			"create trigger stamp after insert on project_notes for each row execute function stamp_note();",
			want: []string{`the trigger project_notes.stamp runs stamp_note, a body that holds a call of query_to_xml`}},
		{name: "a rule the proof cannot clear", migration: "create rule audit as on insert to project_notes do also select query_to_xml('select 1', true, true, '');",
			want: []string{`the rule project_notes.audit holds a call of query_to_xml`}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			tables := "create table projects (key text primary key);\ncreate table sessions (id text primary key);\n" +
				"create table project_controllers (project_key text primary key references projects(key) on delete cascade, session text);\n" +
				"create table project_notes (project_key text, note text);"
			for name, text := range map[string]string{"0001_tables.up.sql": tables, "0002_binding.up.sql": test.migration} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			faults := readBindingMigrations(t, dir).faults(ControllerBinding{Cascades: []BindingCascade{{Table: "projects", Delete: true}}})
			for _, want := range test.want {
				if !slices.ContainsFunc(faults, func(fault string) bool { return strings.Contains(fault, want) }) {
					t.Errorf("the migrations give the faults %q, want one holding %q", faults, want)
				}
			}
		})
	}
}

type bindingMigrations struct {
	foreign   map[string]bindingForeignKey
	functions map[string]map[string]bindingBody
	triggers  map[string]bindingRun
	rules     map[string]bindingRun
	parents   map[string]bool
	unread    []string
}

type bindingForeignKey struct {
	table, references string
	columns           []string
	delete, update    string
}

type bindingBody struct {
	texts, expressions []string
	why                string
}

type bindingRun struct {
	table, run string
}

func readBindingMigrations(t *testing.T, dir string) bindingMigrations {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.up.sql"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatalf("no migrations under %s", dir)
	}
	slices.Sort(paths)
	read := bindingMigrations{foreign: map[string]bindingForeignKey{}, functions: map[string]map[string]bindingBody{}, triggers: map[string]bindingRun{},
		rules: map[string]bindingRun{}, parents: map[string]bool{}}
	for _, path := range paths {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		statements, err := migrationStatements(string(data))
		if err != nil {
			read.unread = append(read.unread, filepath.Base(path)+" is no text Postgres's parser reads: "+err.Error())
			continue
		}
		for _, statement := range statements {
			tree, err := pgquery.Parse(statement)
			if err != nil {
				read.unread = append(read.unread, filepath.Base(path)+" holds a statement Postgres's parser does not read: "+err.Error())
				continue
			}
			for _, raw := range tree.GetStmts() {
				read.read(statement, raw.GetStmt())
			}
		}
	}
	return read
}

func (read bindingMigrations) read(text string, statement *pg_query.Node) {
	switch {
	case statement.GetCreateStmt() != nil:
		created := statement.GetCreateStmt()
		table := relationName(created.GetRelation())
		for _, element := range created.GetTableElts() {
			if column := element.GetColumnDef(); column != nil {
				for _, each := range column.GetConstraints() {
					read.constrain(table, column.GetColname(), each.GetConstraint())
				}
			}
			read.constrain(table, "", element.GetConstraint())
		}
		if table == controllerTable {
			for _, parent := range created.GetInhRelations() {
				read.parents[relationName(parent.GetRangeVar())] = true
			}
		}
	case statement.GetAlterTableStmt() != nil:
		altered := statement.GetAlterTableStmt()
		table := relationName(altered.GetRelation())
		for _, each := range altered.GetCmds() {
			command := each.GetAlterTableCmd()
			switch command.GetSubtype() {
			case pg_query.AlterTableType_AT_AddConstraint:
				read.constrain(table, "", command.GetDef().GetConstraint())
			case pg_query.AlterTableType_AT_DropConstraint:
				delete(read.foreign, table+"."+command.GetName())
			case pg_query.AlterTableType_AT_AddInherit:
				if table == controllerTable {
					read.parents[relationName(command.GetDef().GetRangeVar())] = true
				}
			case pg_query.AlterTableType_AT_DropInherit:
				if table == controllerTable {
					delete(read.parents, relationName(command.GetDef().GetRangeVar()))
				}
			case pg_query.AlterTableType_AT_AttachPartition:
				if relationName(command.GetDef().GetPartitionCmd().GetName()) == controllerTable {
					read.parents[table] = true
				}
			case pg_query.AlterTableType_AT_DetachPartition:
				if relationName(command.GetDef().GetPartitionCmd().GetName()) == controllerTable {
					delete(read.parents, table)
				}
			}
		}
	case statement.GetCreateFunctionStmt() != nil:
		created := statement.GetCreateFunctionStmt()
		name, signature := bindingSignature(created.GetFuncname(), created.GetParameters())
		var body bindingBody
		if created.GetSqlBody() != nil {
			body.texts, body.why = standardTexts(created.GetSqlBody())
		} else {
			language, source := bodyOf(created.GetOptions(), "sql")
			body.texts, body.why = bodyTexts(text, language, source)
			if language == "plpgsql" && body.why == "" {
				body.expressions, body.why = plpgsqlExpressions(text, source)
			}
		}
		if read.functions[name] == nil {
			read.functions[name] = map[string]bindingBody{}
		}
		read.functions[name][signature] = body
	case statement.GetCreateTrigStmt() != nil:
		trigger := statement.GetCreateTrigStmt()
		names := trigger.GetFuncname()
		table := relationName(trigger.GetRelation())
		read.triggers[table+"."+trigger.GetTrigname()] = bindingRun{table: table, run: names[len(names)-1].GetString_().GetSval()}
	case statement.GetRuleStmt() != nil:
		rule := statement.GetRuleStmt()
		table := relationName(rule.GetRelation())
		read.rules[table+"."+rule.GetRulename()] = bindingRun{table: table, run: text}
	case statement.GetDropStmt() != nil:
		read.drop(statement.GetDropStmt())
	}
}

func plpgsqlExpressions(statement, source string) (expressions []string, why string) {
	parsed, err := pgquery.ParsePlPgSqlToJSON(rowtypesAsRecords(statement, source))
	var functions any
	if err == nil {
		err = json.Unmarshal([]byte(parsed), &functions)
	}
	if err != nil {
		return nil, "holds a function whose body Postgres's PL/pgSQL parser does not read: " + err.Error()
	}
	var visit func(node any)
	visit = func(node any) {
		switch node := node.(type) {
		case []any:
			for _, each := range node {
				visit(each)
			}
		case map[string]any:
			for _, key := range slices.Sorted(maps.Keys(node)) {
				if query, ok := jsonAt(node[key], "query").(string); ok && key == "PLpgSQL_expr" {
					expressions = append(expressions, query)
				}
				visit(node[key])
			}
		}
	}
	visit(functions)
	return expressions, ""
}

func (read bindingMigrations) constrain(table, column string, constraint *pg_query.Constraint) {
	if constraint.GetContype() != pg_query.ConstrType_CONSTR_FOREIGN {
		return
	}
	key := bindingForeignKey{table: table, references: relationName(constraint.GetPktable()), delete: constraint.GetFkDelAction(), update: constraint.GetFkUpdAction()}
	for _, each := range constraint.GetPkAttrs() {
		key.columns = append(key.columns, each.GetString_().GetSval())
	}
	name := constraint.GetConname()
	if name == "" {
		columns := []string{column}
		if column == "" {
			columns = nil
			for _, each := range constraint.GetFkAttrs() {
				columns = append(columns, each.GetString_().GetSval())
			}
		}
		name = table + "_" + strings.Join(columns, "_") + "_fkey"
	}
	read.foreign[table+"."+name] = key
}

func (read bindingMigrations) drop(dropped *pg_query.DropStmt) {
	for _, object := range dropped.GetObjects() {
		var names []string
		for _, each := range slices.Concat(object.GetList().GetItems(), object.GetObjectWithArgs().GetObjname()) {
			names = append(names, each.GetString_().GetSval())
		}
		if len(names) == 0 {
			continue
		}
		last := names[len(names)-1]
		switch dropped.GetRemoveType() {
		case pg_query.ObjectType_OBJECT_TABLE:
			table := last
			if len(names) > 1 {
				table = tableName(names[len(names)-2], last)
			}
			maps.DeleteFunc(read.foreign, func(_ string, key bindingForeignKey) bool { return key.table == table || key.references == table })
			maps.DeleteFunc(read.triggers, func(_ string, run bindingRun) bool { return run.table == table })
			maps.DeleteFunc(read.rules, func(_ string, run bindingRun) bool { return run.table == table })
		case pg_query.ObjectType_OBJECT_FUNCTION, pg_query.ObjectType_OBJECT_PROCEDURE, pg_query.ObjectType_OBJECT_ROUTINE:
			with := object.GetObjectWithArgs()
			if with.GetArgsUnspecified() {
				delete(read.functions, last)
				continue
			}
			_, signature := bindingSignature(with.GetObjname(), with.GetObjargs())
			delete(read.functions[last], signature)
		case pg_query.ObjectType_OBJECT_TRIGGER:
			delete(read.triggers, strings.Join(names, "."))
		case pg_query.ObjectType_OBJECT_RULE:
			delete(read.rules, strings.Join(names, "."))
		}
	}
}

func bindingSignature(names, parameters []*pg_query.Node) (string, string) {
	name := names[len(names)-1].GetString_().GetSval()
	var types []string
	for _, each := range parameters {
		argument := each.GetTypeName()
		if parameter := each.GetFunctionParameter(); parameter != nil {
			if mode := parameter.GetMode(); mode == pg_query.FunctionParameterMode_FUNC_PARAM_OUT || mode == pg_query.FunctionParameterMode_FUNC_PARAM_TABLE {
				continue
			}
			argument = parameter.GetArgType()
		}
		typeNames := argument.GetNames()
		if len(typeNames) == 0 {
			types = append(types, "?")
			continue
		}
		types = append(types, typeNames[len(typeNames)-1].GetString_().GetSval()+strings.Repeat("[]", len(argument.GetArrayBounds())))
	}
	return name, name + "(" + strings.Join(types, ", ") + ")"
}

func (read bindingMigrations) binding() ControllerBinding {
	var binding ControllerBinding
	writes := func(action string) bool { return action == "c" || action == "n" || action == "d" }
	written := map[string]bool{controllerTable: true}
	cascade := func(table string, delete bool, columns []string) bool {
		index := slices.IndexFunc(binding.Cascades, func(each BindingCascade) bool { return each.Table == table })
		if index < 0 {
			binding.Cascades = append(binding.Cascades, BindingCascade{Table: table})
			index = len(binding.Cascades) - 1
		}
		held := &binding.Cascades[index]
		changed := delete && !held.Delete
		held.Delete = held.Delete || delete
		for _, column := range columns {
			if !slices.Contains(held.Columns, column) {
				held.Columns, changed = append(held.Columns, column), true
			}
		}
		return changed
	}
	runs := func(texts []string) bool {
		for _, text := range texts {
			statements, err := migrationStatements(text)
			if err != nil {
				return true
			}
			for _, each := range statements {
				scanned, relations := scanSQL(each, nil), relationsOf(each)
				if scanned.unread != "" || !relations.parsed || relations.unnamed || binding.writes(each, relations.writes, scanned.calls) != "" {
					return true
				}
			}
		}
		return false
	}
	called := func(expressions []string) bool {
		for _, expression := range expressions {
			expression = lineCommentsCut(expression)
			scanned, relations := scanSQL(expression, nil), relationsOf(expression)
			switch {
			case scanned.unread != "", slices.ContainsFunc(scanned.calls, func(name string) bool { return slices.Contains(binding.Functions, name) }):
				return true
			case relations.parsed && (relations.unnamed || binding.writes(expression, relations.writes, scanned.calls) != ""):
				return true
			case !relations.parsed && scannedWrite(expression):
				return true
			}
		}
		return false
	}
	for changed := true; changed; {
		changed = false
		for _, name := range slices.Sorted(maps.Keys(read.foreign)) {
			key := read.foreign[name]
			if !written[key.table] {
				continue
			}
			if writes(key.delete) && cascade(key.references, true, nil) {
				written[key.references], changed = true, true
			}
			if writes(key.update) && key.table == controllerTable && cascade(key.references, false, key.columns) {
				changed = true
			}
		}
		for _, name := range slices.Sorted(maps.Keys(read.functions)) {
			if slices.Contains(binding.Functions, name) {
				continue
			}
			for _, body := range read.functions[name] {
				if body.why != "" || runs(body.texts) || called(body.expressions) {
					binding.Functions, changed = append(binding.Functions, name), true
					break
				}
			}
		}
		for _, key := range slices.Sorted(maps.Keys(read.triggers)) {
			if trigger := read.triggers[key]; slices.Contains(binding.Functions, trigger.run) && !slices.Contains(binding.Tables, trigger.table) {
				binding.Tables, changed = append(binding.Tables, trigger.table), true
			}
		}
		for _, key := range slices.Sorted(maps.Keys(read.rules)) {
			if rule := read.rules[key]; runs([]string{rule.run}) && !slices.Contains(binding.Tables, rule.table) {
				binding.Tables, changed = append(binding.Tables, rule.table), true
			}
		}
		for _, parent := range slices.Sorted(maps.Keys(read.parents)) {
			if !slices.Contains(binding.Tables, parent) {
				binding.Tables, changed = append(binding.Tables, parent), true
			}
		}
	}
	cleared := map[string]bool{}
	for name := range read.functions {
		cleared[name] = len(read.functions[name]) > 0 && !slices.Contains(binding.Functions, name)
	}
	for changed := true; changed; {
		changed = false
		for _, name := range slices.Sorted(maps.Keys(read.functions)) {
			bodies := slices.Collect(maps.Values(read.functions[name]))
			if cleared[name] && slices.ContainsFunc(bodies, func(body bindingBody) bool { return body.block(cleared) != "" }) {
				cleared[name], changed = false, true
			}
		}
	}
	maps.DeleteFunc(cleared, func(_ string, clear bool) bool { return !clear })
	binding.Cleared = slices.Sorted(maps.Keys(cleared))
	slices.SortFunc(binding.Cascades, func(x, y BindingCascade) int { return strings.Compare(x.Table, y.Table) })
	for index := range binding.Cascades {
		slices.Sort(binding.Cascades[index].Columns)
	}
	slices.Sort(binding.Functions)
	slices.Sort(binding.Tables)
	return binding
}

func (body bindingBody) block(cleared map[string]bool) string {
	if body.why != "" {
		return body.why
	}
	if block := bindingBlock(body.texts, cleared); block != "" {
		return "a body that holds " + block
	}
	for _, expression := range body.expressions {
		scanned := scanSQL(lineCommentsCut(expression), readOnlyFunctions)
		if scanned.unread != "" {
			return "a body that holds an expression " + scanned.unread
		}
		if at := slices.IndexFunc(scanned.unproven, func(name string) bool { return !writesNoTable(name) && !cleared[name] }); at >= 0 {
			return "a body that holds a call of " + scanned.unproven[at]
		}
	}
	return ""
}

func bindingBlock(texts []string, cleared map[string]bool) string {
	for _, text := range texts {
		statements, err := migrationStatements(text)
		if err != nil {
			return "a text Postgres's parser does not split"
		}
		for _, each := range statements {
			scanned := scanSQL(each, readOnlyFunctions)
			if scanned.unread != "" {
				return "a statement " + scanned.unread
			}
			if at := slices.IndexFunc(scanned.unproven, func(name string) bool { return !writesNoTable(name) && !cleared[name] }); at >= 0 {
				return "a call of " + scanned.unproven[at]
			}
		}
	}
	return ""
}

func (read bindingMigrations) faults(binding ControllerBinding) []string {
	faults := slices.Clone(read.unread)
	for _, name := range slices.Sorted(maps.Keys(read.foreign)) {
		if key := read.foreign[name]; key.table == controllerTable && len(key.columns) == 0 && slices.Contains([]string{"c", "n", "d"}, key.update) {
			faults = append(faults, "the foreign key "+name+" writes "+controllerTable+" on an update of "+key.references+" and names no column it references: name them")
		}
	}
	derived := read.binding()
	if !slices.EqualFunc(binding.Cascades, derived.Cascades, func(x, y BindingCascade) bool {
		return x.Table == y.Table && x.Delete == y.Delete && slices.Equal(x.Columns, y.Columns)
	}) {
		faults = append(faults, fmt.Sprintf("Census.ControllerBinding.Cascades is %v, and %v are the foreign keys of the migrations whose action writes %s: set it to theirs",
			binding.Cascades, derived.Cascades, controllerTable))
	}
	if !slices.Equal(binding.Functions, derived.Functions) {
		faults = append(faults, fmt.Sprintf("Census.ControllerBinding.Functions is %v, and %v are the functions of the migrations whose body writes %s or "+
			"is no text the census reads: set it to theirs", binding.Functions, derived.Functions, controllerTable))
	}
	if !slices.Equal(binding.Tables, derived.Tables) {
		faults = append(faults, fmt.Sprintf("Census.ControllerBinding.Tables is %v, and %v are the tables of the migrations whose trigger, rule or "+
			"inheritance writes %s: set it to theirs", binding.Tables, derived.Tables, controllerTable))
	}
	if !slices.Equal(binding.Cleared, derived.Cleared) {
		faults = append(faults, fmt.Sprintf("Census.ControllerBinding.Cleared is %v, and %v are the functions of the migrations whose body writes no table of "+
			"%s and calls only built-ins readOnlyBuiltins, lockingFunctions or tablelessBuiltins names, functions of readOnlyFunctions, and others of them: "+
			"set it to theirs",
			binding.Cleared, derived.Cleared, controllerTable))
	}
	cleared := map[string]bool{}
	for _, name := range derived.Cleared {
		cleared[name] = true
	}
	for _, key := range slices.Sorted(maps.Keys(read.triggers)) {
		trigger := read.triggers[key]
		if slices.Contains(derived.Functions, trigger.run) || cleared[trigger.run] {
			continue
		}
		why := "no function of the migrations"
		for _, signature := range slices.Sorted(maps.Keys(read.functions[trigger.run])) {
			if block := read.functions[trigger.run][signature].block(cleared); block != "" {
				why = block
			}
		}
		faults = append(faults, "the trigger "+key+" runs "+trigger.run+", "+why+", which the census neither clears of writing "+controllerTable+
			" nor counts among the functions that write it, so a statement that writes "+trigger.table+" can run what the census does not read")
	}
	for _, key := range slices.Sorted(maps.Keys(read.rules)) {
		if rule := read.rules[key]; !slices.Contains(derived.Tables, rule.table) {
			if block := bindingBlock([]string{rule.run}, cleared); block != "" {
				faults = append(faults, "the rule "+key+" holds "+block+", which the census neither clears of writing "+controllerTable+
					" nor counts among what writes it, so a statement that writes "+rule.table+" can run what the census does not read")
			}
		}
	}
	return faults
}
