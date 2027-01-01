package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const moveFixturePath = "example.com/fixture/api"

func loadMoveFixture(t *testing.T, path, source string) (*pkg, *token.FileSet) {
	t.Helper()
	l := loader{fset: token.NewFileSet()}
	f, err := l.parse("fixture.go", []byte(source))
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	p, errs := l.check(path, []*file{f}, nil)
	if len(errs) != 0 {
		t.Fatalf("type-check %s: %v", path, errors.Join(errs...))
	}
	p.collect()
	return p, l.fset
}

func moveFixtureDecl(t *testing.T, p *pkg, name string) *decl {
	t.Helper()
	for _, d := range p.decls {
		if d.name() == name {
			return d
		}
	}
	t.Fatalf("fixture has no declaration %s", name)
	return nil
}

func TestPlanMovesWarnsWhenALabelLosesToALowerUser(t *testing.T) {
	const placements = "file\tname\tpackage\nfixture.go\tissueCount\tissues\nfixture.go\tlegionCount\tlegion\nfixture.go\tlegionName\tlegion\n"
	const source = `package api

func issueCount() int { return legionCount() }

func legionCount() int { return 1 }

func legionName() string { return "legion" }

func added() string { return legionName() }
`
	p, _ := loadMoveFixture(t, moveFixturePath, source)
	plan, warnings, err := planMovesWithDiagnostics(p, strings.NewReader(placements), []string{"issues", "legion"})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	for name, want := range map[string]string{"issueCount": "issues", "legionCount": "issues", "legionName": "legion", "added": "api"} {
		if got := plan[moveFixtureDecl(t, p, name)]; got != want {
			t.Errorf("destination of %s = %q, want %q", name, got, want)
		}
	}
	want := []string{
		"placement row 3 labels fixture.go:legionCount legion, but it goes to issues: fixture.go:issueCount (issues) uses fixture.go:legionCount",
		"unplaced declaration retained in api: fixture.go:added",
	}
	if !slices.Equal(warnings, want) {
		t.Fatalf("warnings = %q, want %q", warnings, want)
	}
}

func TestPlanMovesReportsUpwardUse(t *testing.T) {
	const placements = "file\tname\tpackage\nfixture.go\treadCount\t!core\nfixture.go\tretainedCount\tapi\n"
	const source = `package api

func retainedCount() int { return 7 }

func readCount() int {
%s
	return retainedCount()
}
`
	for _, tc := range []struct {
		name       string
		localDecl  string
		wantUpward bool
	}{
		{name: "package function", wantUpward: true},
		{name: "shadowed function", localDecl: "retainedCount := func() int { return 7 }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, _ := loadMoveFixture(t, moveFixturePath, fmt.Sprintf(source, tc.localDecl))
			caller := moveFixtureDecl(t, p, "readCount")
			callee := moveFixtureDecl(t, p, "retainedCount")
			plan, _, err := planMovesWithDiagnostics(p, strings.NewReader(placements), nil)
			if plan[caller] != "core" || plan[callee] != "api" {
				t.Fatalf("destinations for readCount and retainedCount = %q and %q, want core and api (error %v)", plan[caller], plan[callee], err)
			}
			if !tc.wantUpward {
				if err != nil {
					t.Fatalf("plan with a local callee: %v", err)
				}
				return
			}
			var diagnostics *movePlanDiagnostics
			if !errors.As(err, &diagnostics) || len(diagnostics.Blockers) != 1 {
				t.Fatalf("plan error = %v, want one upward dependency", err)
			}
			blocker := diagnostics.Blockers[0]
			if !strings.Contains(blocker, "upward dependency") ||
				!strings.Contains(blocker, "readCount (core) uses fixture.go:retainedCount (api)") {
				t.Fatalf("blocker = %q, want an upward edge from readCount in core to retainedCount in api", blocker)
			}
		})
	}
}

func TestPlacementRowNumbersNeedTheNameTheyMean(t *testing.T) {
	// The second declaration names commentJudge before another identifier, so a check that keeps
	// only the last identifier it visits would miss it.
	const source = `package api

func askJudge() int { return 1 }

func commentJudge() int { return 2 }

const one = 1

var (
	_ = askJudge()
	_ = commentJudge() + one
)
`
	const header = "file\tname\tpackage\n"
	p, _ := loadMoveFixture(t, moveFixturePath, source)
	var blanks []*decl
	for _, d := range p.decls {
		if d.name() == "_" {
			blanks = append(blanks, d)
		}
	}
	if len(blanks) != 2 {
		t.Fatalf("fixture has %d blank declarations, want 2", len(blanks))
	}
	t.Run("number alone", func(t *testing.T) {
		_, _, err := planMovesWithDiagnostics(p, strings.NewReader(header+"fixture.go\t_#2\t!core\n"), nil)
		if err == nil || !strings.Contains(err.Error(), "placement row 2 places fixture.go:_#2 by its number alone") {
			t.Fatalf("plan error = %v, want a refusal of a row that names its declaration by number alone", err)
		}
	})
	t.Run("number that moved", func(t *testing.T) {
		plan, _, err := planMovesWithDiagnostics(p, strings.NewReader(header+"fixture.go\t_#1=commentJudge\t!core\n"), nil)
		var diagnostics *movePlanDiagnostics
		if !errors.As(err, &diagnostics) || len(diagnostics.Blockers) != 1 ||
			!strings.Contains(diagnostics.Blockers[0], "placement row 2: fixture.go:_#1 does not name commentJudge") {
			t.Fatalf("plan error = %v, want one blocker for the row whose number now finds askJudge's declaration", err)
		}
		if plan[blanks[0]] == "core" {
			t.Errorf("the refused row still placed askJudge's declaration in core")
		}
	})
	t.Run("number with its name", func(t *testing.T) {
		plan, _, err := planMovesWithDiagnostics(p, strings.NewReader(header+"fixture.go\t_#2=commentJudge\t!core\n"), nil)
		if err != nil {
			t.Fatalf("plan with a named numbered row: %v", err)
		}
		if plan[blanks[1]] != "core" || plan[blanks[0]] != "api" {
			t.Fatalf("destinations of the two blank declarations = %q and %q, want api and core", plan[blanks[0]], plan[blanks[1]])
		}
	})
}

func TestAuditMovePreservesInterfaceDispatch(t *testing.T) {
	const source = `package api

type worker struct{}

func (worker) %[1]s() int { return 7 }

type action interface { %[1]s() int }

func dispatch() int {
	if handler, ok := any(worker{}).(action); ok {
		return handler.%[1]s()
	}
	return 0
}
`
	for _, tc := range []struct {
		name     string
		method   string
		wantLoss bool
	}{
		{name: "private method", method: "apply", wantLoss: true},
		{name: "exported method", method: "Apply"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, fset := loadMoveFixture(t, moveFixturePath, fmt.Sprintf(source, tc.method))
			dest := make(map[*decl]string, len(p.decls))
			for _, d := range p.decls {
				dest[d] = "api"
			}
			dest[moveFixtureDecl(t, p, "worker")] = "core"
			dest[moveFixtureDecl(t, p, "worker."+tc.method)] = "core"

			findings, err := auditMove(p, fset, dest)
			if !tc.wantLoss {
				if err != nil {
					t.Fatalf("audit with an exported method: %v (findings: %v)", err, findings)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "type assertion") || !strings.Contains(err.Error(), "changes match from true to false") {
				t.Fatalf("audit error = %v, want loss of the worker-to-action type assertion (findings: %v)", err, findings)
			}
		})
	}
}

func TestRenderFilePreservesIotaValues(t *testing.T) {
	const source = `package api

const (
	_ = 1 << iota
	readBit
	writeBit
)

var apiOnly = 7
`
	p, fset := loadMoveFixture(t, moveFixturePath, source)
	group := p.declOf(p.types.Scope().Lookup("readBit"))
	if group == nil {
		t.Fatal("fixture has no declaration for readBit")
	}
	out, err := renderFile(fset, group.file, "core", []renderedDecl{{source: group}})
	if err != nil {
		t.Fatalf("render iota group: %v", err)
	}
	moved, _ := loadMoveFixture(t, moveFixturePath+"/core", string(out))
	if got := moved.types.Name(); got != "core" {
		t.Errorf("rendered package = %q, want core", got)
	}
	if moved.types.Scope().Lookup("apiOnly") != nil {
		t.Error("rendered package contains the unselected apiOnly declaration")
	}
	for _, name := range []string{"readBit", "writeBit"} {
		before := p.types.Scope().Lookup(name).(*types.Const)
		after, ok := moved.types.Scope().Lookup(name).(*types.Const)
		if !ok {
			t.Errorf("rendered package has no constant %s", name)
			continue
		}
		if !constant.Compare(before.Val(), token.EQL, after.Val()) {
			t.Errorf("rendered %s = %s, want %s", name, after.Val(), before.Val())
		}
	}
}

func TestRenderFileInsertsBeforeReplacementAtSameOffset(t *testing.T) {
	const source = `package api

type value struct{ first, n, renamed int }

var sample = value{n: 1}
`
	p, fset := loadMoveFixture(t, moveFixturePath, source)
	sample := moveFixtureDecl(t, p, "sample")
	key := strings.Index(source, "n: 1")
	out, err := renderFile(fset, sample.file, "core", []renderedDecl{
		{source: moveFixtureDecl(t, p, "value")},
		{source: sample, edits: []textEdit{
			{start: key, end: key + 1, text: "renamed"},
			{start: key, end: key, text: "first: 2, "},
		}},
	})
	if err != nil {
		t.Fatalf("render insertion at replacement start: %v", err)
	}
	moved, _ := loadMoveFixture(t, moveFixturePath+"/core", string(out))
	var entries []string
	for node := range ast.Preorder(moved.files[0].ast) {
		if entry, ok := node.(*ast.KeyValueExpr); ok {
			name, ok := entry.Key.(*ast.Ident)
			if !ok {
				t.Fatalf("rendered struct key has type %T, want identifier", entry.Key)
			}
			entries = append(entries, fmt.Sprintf("%s:%v", name.Name, moved.info.Types[entry.Value].Value))
		}
	}
	if want := []string{"first:2", "renamed:1"}; !slices.Equal(entries, want) {
		t.Errorf("rendered entries = %v, want %v", entries, want)
	}
}

// The API stands in a module of its own or deep in the one of the repository; its imports form the
// last group either way.
func TestNewImportsGroupThoseOfTheRepositoryLast(t *testing.T) {
	for _, module := range []string{"example.com/team/envoy", "example.com/team/all/packages/envoy"} {
		r := fileRenderer{own: repositoryPath(module + "/internal/dispatch/api/core")}
		got := r.newImports([]renderImport{
			{alias: "context", path: "context"},
			{alias: "chi", path: "example.org/chi"},
			{alias: "store", path: module + "/internal/dispatch/store"},
		})
		want := "\"context\"\n\nchi \"example.org/chi\"\n\n\"" + module + "/internal/dispatch/store\"\n"
		if got != want {
			t.Errorf("imports of module %s:\n%swant:\n%s", module, got, want)
		}
	}
}

func TestRewriteKeepsPromotedFieldWhenExportingMethod(t *testing.T) {
	const path = "example.com/fixture/internal/dispatch/api"
	const source = `package api

type details struct{ Title string }
type Panel struct{ details }

func (Panel) title() int { return 7 }

func present(p Panel) (string, int) {
	return p.Title, p.title()
}
`
	p, fset := loadMoveFixture(t, path, source)
	dest := map[*decl]string{
		moveFixtureDecl(t, p, "details"):     "core",
		moveFixtureDecl(t, p, "Panel"):       "core",
		moveFixtureDecl(t, p, "Panel.title"): "core",
		moveFixtureDecl(t, p, "present"):     "api",
	}
	rw, err := newRewrite(p, fset, dest)
	if err != nil {
		t.Fatalf("plan rewrites: %v", err)
	}
	root := censusFixtureRoot(t)
	writeCensusFixture(t, root, censusFixtureFile, "")
	output, err := rw.prepare(root)
	if err != nil {
		t.Fatalf("prepare rewritten packages: %v", err)
	}
	l := loader{fset: fset, ctx: build.Default, path: path}
	if err := l.checkOutput(root, output); err != nil {
		t.Fatalf("type-check rewritten field access and method call: %v", err)
	}

	core, _ := loadMoveFixture(t, path+"/core", string(output[filepath.Join(root, "core", "fixture.go")]))
	panel := core.types.Scope().Lookup("Panel")
	if panel == nil {
		t.Fatal("rewritten core package has no Panel")
	}
	field, index, _ := types.LookupFieldOrMethod(panel.Type(), false, nil, "Title")
	if _, ok := field.(*types.Var); !ok || len(index) < 2 {
		t.Errorf("Panel.Title resolves to %v via %v, want the promoted field", field, index)
	}
	methods := types.NewMethodSet(panel.Type())
	if methods.Len() != 1 || !methods.At(0).Obj().Exported() {
		t.Errorf("rewritten Panel method set = %s, want one exported method", methods)
	}
}

type fixtureImporter map[string]*types.Package

func (imp fixtureImporter) Import(path string) (*types.Package, error) {
	if p := imp[path]; p != nil {
		return p, nil
	}
	return nil, fmt.Errorf("fixture has no package %s", path)
}

// TestWrapperModeMovesServerMethods runs a move after an earlier one: the api server already wraps
// core.Server, and its methods leave for two subjects and for core.
func TestWrapperModeMovesServerMethods(t *testing.T) {
	const path = "example.com/fixture/internal/dispatch/api"
	const coreSource = `package core

type Server struct{ Count int }

const Zero = 0

func (s *Server) Base() int { return s.Count }
`
	const source = `package api

import "example.com/fixture/internal/dispatch/api/core"

type server struct {
	*core.Server
	openAPI int
}

func (s *server) count() int { return s.Base() + s.Server.Count }

func (s *server) bump() int { return s.Server.Count + 1 }

func (s *server) twice() int { return s.count()*2 + s.bump() }

func (s *server) spec() int { return s.openAPI }

func start(c *core.Server) int { return (&server{Server: c}).twice() + (&server{Server: c}).spec() }

const limitCount = 7

func (s *server) limit() int { return limitCount + s.Base() }
`
	root := filepath.Join(t.TempDir(), "internal", "dispatch", "api")
	if err := os.MkdirAll(filepath.Join(root, "core"), 0o755); err != nil {
		t.Fatal(err)
	}
	// An existing file of another name: the moved method lands in a new core file beside it, and its
	// names count against what core already declares.
	if err := os.WriteFile(filepath.Join(root, "core", "server.go"), []byte(coreSource), 0o644); err != nil {
		t.Fatal(err)
	}
	core, _ := loadMoveFixture(t, path+"/core", coreSource)
	l := loader{fset: token.NewFileSet(), ctx: build.Default, path: path}
	f, err := l.parse("fixture.go", []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	p, errs := l.check(path, []*file{f}, fixtureImporter{path + "/core": core.types})
	if len(errs) != 0 {
		t.Fatalf("type-check api fixture: %v", errors.Join(errs...))
	}
	p.dir = root
	p.collect()
	// A file built only without the test tag follows its twin, here to core. Its blank and dot
	// imports stay, since no selector names them, and so does the one whose path ends in a version.
	const leftOut = `//go:build !testhooks

package api

import (
	. "example.com/fixture/shared"
	_ "example.com/fixture/register"

	"example.com/fixture/internal/dispatch/api/core"
	"example.com/fixture/rows/v5"
)

func (s *server) bump() int { return core.Zero + rows.None }
`
	if err := os.WriteFile(filepath.Join(root, "fixture_nohooks.go"), []byte(leftOut), 0o644); err != nil {
		t.Fatal(err)
	}
	// A local name hides the package constant of its spelling only inside its own block: the last
	// return names the constant, which goes to core while the file goes to issues.
	const shadowed = `//go:build !testhooks

package api

func (s *server) limit() int {
	if limitCount := s.Base(); limitCount > 0 {
		return limitCount
	}
	return limitCount
}
`
	if err := os.WriteFile(filepath.Join(root, "limit_nohooks.go"), []byte(shadowed), 0o644); err != nil {
		t.Fatal(err)
	}
	p.leftOut = []string{"fixture_nohooks.go", "limit_nohooks.go"}
	dest := map[*decl]string{
		moveFixtureDecl(t, p, "server"):       "api",
		moveFixtureDecl(t, p, "server.count"): "issues",
		moveFixtureDecl(t, p, "server.bump"):  "core",
		moveFixtureDecl(t, p, "server.twice"): "documents",
		moveFixtureDecl(t, p, "server.spec"):  "api",
		moveFixtureDecl(t, p, "start"):        "api",
		moveFixtureDecl(t, p, "limitCount"):   "core",
		moveFixtureDecl(t, p, "server.limit"): "issues",
	}
	if p.serverWrapper(moveFixtureDecl(t, p, "server")) == nil {
		t.Fatal("the api server that embeds *core.Server is not recognised as a wrapper")
	}
	if blockers := wrapperFieldBlockers(p, dest); len(blockers) != 0 {
		t.Fatalf("blockers with openAPI kept in api = %v, want none", blockers)
	}
	moved := maps.Clone(dest)
	moved[moveFixtureDecl(t, p, "server.spec")] = "issues"
	if blockers := wrapperFieldBlockers(p, moved); len(blockers) != 1 || !strings.Contains(blockers[0], "server.spec (issues) uses the api server field openAPI") {
		t.Fatalf("blockers with openAPI moved to issues = %v, want one for server.spec", blockers)
	}

	rw, err := newRewrite(p, l.fset, dest)
	if err != nil {
		t.Fatalf("plan rewrites: %v", err)
	}
	if !rw.wrapper {
		t.Fatal("rewriter is not in wrapper mode")
	}
	l.ctx.BuildTags = []string{"testhooks"}
	rw.ctx = l.ctx
	writeCensusFixture(t, root, censusFixtureFile, "")
	output, err := rw.prepare(root)
	if err != nil {
		t.Fatalf("prepare rewritten packages: %v", err)
	}
	if err := l.checkOutput(root, output); err != nil {
		t.Fatalf("type-check the moved server methods: %v\nfixture.go:\n%s", err, output[filepath.Join(root, "fixture.go")])
	}
	// The moved constant takes the name core gives it. A rewritten file of the tags names core under
	// the alias the mover chooses; a file built only without them names it core.
	limitName := rw.renamed(p.types.Scope().Lookup("limitCount"))
	limitCount := "core." + limitName
	for file, want := range map[string][]string{
		"issues/fixture.go":             {"func (s *Server) CountForAPI() int", "s.Server.Count", "." + limitName + " + s.Base()"},
		"issues/server_embedding.go":    {"type Server struct", "*core.Server"},
		"documents/fixture.go":          {"func (s *Server) Twice() int", "issues.Of(s.Server).CountForAPI()", "s.Bump()"},
		"core/fixture.go":               {"func (s *Server) Bump() int", "return s.Count + 1"},
		"fixture.go":                    {"documents.Of((&server{Server: c}).Server).Twice()", "(&server{Server: c}).spec()"},
		"documents/server_embedding.go": {"type Server struct"},
		"core/fixture_nohooks.go": {"//go:build !testhooks", "package core", "func (s *Server) Bump() int { return Zero + rows.None }", `"example.com/fixture/rows/v5"`,
			`_ "example.com/fixture/register"`, `. "example.com/fixture/shared"`},
		"issues/limit_nohooks.go": {"//go:build !testhooks", "package issues", "(s *Server) ",
			"if limitCount := s.Base(); limitCount > 0 {\n\t\treturn limitCount\n\t}", "\treturn " + limitCount + "\n}",
			`"example.com/fixture/internal/dispatch/api/core"`},
	} {
		got := string(output[filepath.Join(root, file)])
		for _, text := range want {
			if !strings.Contains(got, text) {
				t.Errorf("%s lacks %q:\n%s", file, text, got)
			}
		}
	}
	if got := string(output[filepath.Join(root, "core", "fixture_nohooks.go")]); strings.Contains(got, `"example.com/fixture/internal/dispatch/api/core"`) {
		t.Errorf("core/fixture_nohooks.go still imports core:\n%s", got)
	}
	for _, name := range []string{"fixture_nohooks.go", "limit_nohooks.go"} {
		if content, staged := output[filepath.Join(root, name)]; !staged || content != nil {
			t.Errorf("%s is not removed from api: staged %v, content %q", name, staged, content)
		}
	}
	for _, line := range []string{
		"file built only without the tags the mover reads: fixture_nohooks.go goes to core with its twins",
		"file built only without the tags the mover reads: limit_nohooks.go goes to issues with its twins",
	} {
		if !slices.Contains(rw.twinReport, line) {
			t.Errorf("twin report = %q, want %q", rw.twinReport, line)
		}
	}
	for name, test := range map[string]struct{ source, want string }{
		"parted_nohooks.go": {"func (s *server) bump() int { return 0 }\n\nfunc (s *server) count() int { return 0 }\n", "its twins go to core and to issues"},
		"orphan_nohooks.go": {"func orphan() {}\n", "it declares orphan, which no file the tags admit declares"},
		"calls_nohooks.go":  {"func (s *server) spec() int { return s.count() }\n", "it calls count, a method of the server that goes to issues"},
	} {
		source := "//go:build !testhooks\n\npackage api\n\n" + test.source
		if err := os.WriteFile(filepath.Join(root, name), []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
		if _, _, err := rw.twinFile(root, name); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: err = %v, want %q", name, err, test.want)
		}
	}
}

// TestWrapperModeRefusesEmbeddedNameShadows covers a method that gets a name a Server that embeds
// core.Server already has: a call through that Server would find its own method instead.
func TestWrapperModeRefusesEmbeddedNameShadows(t *testing.T) {
	const path = "example.com/fixture/internal/dispatch/api"
	const coreSource = `package core

type Server struct{ Count int }
`
	const source = `package api

import "example.com/fixture/internal/dispatch/api/core"

type server struct {
	*core.Server
}

func (s *server) bump() int { return s.Count }

func (s *server) Bump() int { return 0 }

func (s *server) Peek() int { return 1 }

func (s *server) use() int { return s.bump() }
`
	root := filepath.Join(t.TempDir(), "internal", "dispatch", "api")
	for name, content := range map[string]string{
		"core/server.go":   coreSource,
		"issues/server.go": "package issues\n\nimport \"example.com/fixture/internal/dispatch/api/core\"\n\ntype Server struct{ *core.Server }\n\nfunc (s *Server) Peek() int { return 2 }\n",
	} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	core, _ := loadMoveFixture(t, path+"/core", coreSource)
	l := loader{fset: token.NewFileSet(), ctx: build.Default, path: path}
	f, err := l.parse("fixture.go", []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	p, errs := l.check(path, []*file{f}, fixtureImporter{path + "/core": core.types})
	if len(errs) != 0 {
		t.Fatalf("type-check api fixture: %v", errors.Join(errs...))
	}
	p.dir = root
	p.collect()
	dest := map[*decl]string{
		moveFixtureDecl(t, p, "server"):      "api",
		moveFixtureDecl(t, p, "server.bump"): "core",
		moveFixtureDecl(t, p, "server.Bump"): "api",
		moveFixtureDecl(t, p, "server.Peek"): "api",
		moveFixtureDecl(t, p, "server.use"):  "issues",
	}
	rw, err := newRewrite(p, l.fset, dest)
	if err != nil {
		t.Fatalf("plan rewrites: %v", err)
	}
	bump := p.info.Defs[moveFixtureDecl(t, p, "server.bump").node.(*ast.FuncDecl).Name]
	if got := rw.renamed(bump); got != "BumpForAPI" {
		t.Errorf("server.bump in core is named %s, want BumpForAPI beside the api server's Bump", got)
	}
	moved := maps.Clone(dest)
	moved[moveFixtureDecl(t, p, "server.Peek")] = "core"
	if _, err := newRewrite(p, l.fset, moved); err == nil || !strings.Contains(err.Error(), "embedded name: fixture.go:server.Peek goes to core.Server as Peek, and the issues Server") {
		t.Errorf("Peek moved to core beside issues.Server's Peek: err = %v", err)
	}
}

// TestCheckOutputReadsRewrittenOutsidePackages type-checks a package of the api that imports an
// outside package whose exported function takes a moved type, directly and through an unchanged
// package between the two. Export data from before the move would name the type in api.
func TestCheckOutputReadsRewrittenOutsidePackages(t *testing.T) {
	const module = "example.com/fixture"
	const path = module + "/internal/dispatch/api"
	moduleDir := t.TempDir()
	root := filepath.Join(moduleDir, "internal", "dispatch", "api")
	before := map[string]string{
		"internal/dispatch/api/api.go": "package api\n\ntype Deps struct{ N int }\n",
		"app/app.go":                   "package app\n\nimport \"" + path + "\"\n\nfunc Mount(d api.Deps) int { return d.N }\n",
		"mid/mid.go":                   "package mid\n\nimport \"" + module + "/app\"\n\nvar Mount = app.Mount\n",
	}
	for name, content := range before {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(moduleDir, name)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(moduleDir, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	output := fileChanges{
		filepath.Join(root, "api.go"):              []byte("package api\n"),
		filepath.Join(root, "core", "core.go"):     []byte("package core\n\ntype Deps struct{ N int }\n"),
		filepath.Join(moduleDir, "app", "app.go"):  []byte("package app\n\nimport \"" + path + "/core\"\n\nfunc Mount(d core.Deps) int { return d.N }\n"),
		filepath.Join(root, "issues", "use.go"):    []byte("package issues\n\nimport (\n\t\"" + module + "/app\"\n\t\"" + path + "/core\"\n)\n\nfunc Use() int { return app.Mount(core.Deps{N: 1}) }\n"),
		filepath.Join(root, "documents", "use.go"): []byte("package documents\n\nimport (\n\t\"" + module + "/mid\"\n\t\"" + path + "/core\"\n)\n\nfunc Use() int { return mid.Mount(core.Deps{N: 2}) }\n"),
	}
	l := loader{fset: token.NewFileSet(), ctx: build.Default, path: path, dir: root}
	if err := l.checkOutput(root, output); err != nil {
		t.Fatalf("type-check the packages that use the rewritten outside package: %v", err)
	}
	// The control: a call that does not fit the rewritten function still fails.
	output[filepath.Join(root, "documents", "use.go")] = []byte("package documents\n\nimport \"" + module + "/mid\"\n\nfunc Use() int { return mid.Mount(2) }\n")
	if err := l.checkOutput(root, output); err == nil || !strings.Contains(err.Error(), "documents") {
		t.Errorf("a wrong argument through mid passed the check: err = %v", err)
	}
}

// TestWrapperModeKeepsLocalServers moves functions that make the api server in a local variable,
// and a server method that calls a method of an interface it declares. Outside api the local holds
// the destination's own Server, and the interface method is not a method of the server.
func TestWrapperModeKeepsLocalServers(t *testing.T) {
	const path = "example.com/fixture/internal/dispatch/api"
	const coreSource = `package core

type Server struct{ N int }
`
	const source = `package api

import "example.com/fixture/internal/dispatch/api/core"

type server struct {
	*core.Server
}

func (s *server) size() int { return s.N }

func (s *server) check(v any) bool {
	probe, ok := v.(interface{ Matches(int) bool })
	return !ok || probe.Matches(s.size())
}

func Run(c *core.Server) int {
	s := &server{Server: c}
	return s.size()
}

func Boot(c *core.Server) (*server, int) {
	s := &server{Server: c}
	return s, s.size()
}
`
	root := filepath.Join(t.TempDir(), "internal", "dispatch", "api")
	if err := os.MkdirAll(filepath.Join(root, "core"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "core", "server.go"), []byte(coreSource), 0o644); err != nil {
		t.Fatal(err)
	}
	core, _ := loadMoveFixture(t, path+"/core", coreSource)
	l := loader{fset: token.NewFileSet(), ctx: build.Default, path: path}
	f, err := l.parse("fixture.go", []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	p, errs := l.check(path, []*file{f}, fixtureImporter{path + "/core": core.types})
	if len(errs) != 0 {
		t.Fatalf("type-check api fixture: %v", errors.Join(errs...))
	}
	p.dir = root
	p.collect()
	dest := map[*decl]string{
		moveFixtureDecl(t, p, "server"):       "api",
		moveFixtureDecl(t, p, "server.size"):  "issues",
		moveFixtureDecl(t, p, "server.check"): "issues",
		moveFixtureDecl(t, p, "Run"):          "issues",
		moveFixtureDecl(t, p, "Boot"):         "issues",
	}
	rw, err := newRewrite(p, l.fset, dest)
	if err != nil {
		t.Fatalf("plan rewrites: %v", err)
	}
	rw.ctx = l.ctx
	writeCensusFixture(t, root, censusFixtureFile, "")
	output, err := rw.prepare(root)
	if err != nil {
		t.Fatalf("prepare rewritten packages: %v", err)
	}
	moved := string(output[filepath.Join(root, "issues", "fixture.go")])
	if err := l.checkOutput(root, output); err != nil {
		t.Fatalf("type-check the moved functions: %v\nissues/fixture.go:\n%s", err, moved)
	}
	for _, text := range []string{"probe.Matches(s.size())", "s := &Server{Server: c}\n\treturn s.size()", "return s.Server, s.size()", "func Boot(c *core.Server) (*core.Server, int)"} {
		if !strings.Contains(moved, text) {
			t.Errorf("issues/fixture.go lacks %q:\n%s", text, moved)
		}
	}
	if strings.Contains(moved, "{Server: probe}") || strings.Contains(moved, "{Server: s}") {
		t.Errorf("issues/fixture.go wraps a value that is not a core.Server:\n%s", moved)
	}
}

// TestWrapperModeExportsForwardedSignatureTypes moves a server method whose parameter and result
// types go with it, while api keeps a method expression of it. The closure that replaces the
// method expression names both types, so they are exported.
func TestWrapperModeExportsForwardedSignatureTypes(t *testing.T) {
	const path = "example.com/fixture/internal/dispatch/api"
	const coreSource = `package core

type Server struct{ N int }
`
	const source = `package api

import "example.com/fixture/internal/dispatch/api/core"

type server struct {
	*core.Server
}

type part struct{ n int }

type read struct{ n int }

func (s *server) readPart(p part) read { return read{n: p.n + s.N} }

var reader = (*server).readPart

func (s *server) count(rows map[*part]*[2]read, each func(...part) []read, out chan read) int {
	return len(rows) + s.N
}

var counter = (*server).count

func route(s *server, n int) int { return n + s.N }

func pick(s *server, p part) read { return read{n: p.n + s.N} }

type holder struct{ s *server }

func boot(c *core.Server) (*server, error) {
	s := &server{Server: c}
	return s, nil
}
`
	// The test bridges lend a function that takes the api server and goes to core, one that goes
	// to a subject, and a field of the api server in a struct that goes to a subject.
	const bridges = `package api

var RouteForTest = route

var PickForTest = pick

func HolderSForTest(v *holder) *server { return v.s }

var BootForTest = boot

var started, _ = BootForTest(nil)

var _ *server = started
`
	root := filepath.Join(t.TempDir(), "internal", "dispatch", "api")
	if err := os.MkdirAll(filepath.Join(root, "core"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "core", "server.go"), []byte(coreSource), 0o644); err != nil {
		t.Fatal(err)
	}
	core, _ := loadMoveFixture(t, path+"/core", coreSource)
	l := loader{fset: token.NewFileSet(), ctx: build.Default, path: path}
	f, err := l.parse("fixture.go", []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	bridge, err := l.parse("bridge_shared_testhooks.go", []byte(bridges))
	if err != nil {
		t.Fatal(err)
	}
	p, errs := l.check(path, []*file{f, bridge}, fixtureImporter{path + "/core": core.types})
	if len(errs) != 0 {
		t.Fatalf("type-check api fixture: %v", errors.Join(errs...))
	}
	p.dir = root
	p.collect()
	dest := map[*decl]string{
		moveFixtureDecl(t, p, "server"):          "api",
		moveFixtureDecl(t, p, "part"):            "issues",
		moveFixtureDecl(t, p, "read"):            "issues",
		moveFixtureDecl(t, p, "server.readPart"): "issues",
		moveFixtureDecl(t, p, "reader"):          "api",
		moveFixtureDecl(t, p, "server.count"):    "issues",
		moveFixtureDecl(t, p, "counter"):         "api",
		moveFixtureDecl(t, p, "route"):           "core",
		moveFixtureDecl(t, p, "pick"):            "issues",
		moveFixtureDecl(t, p, "holder"):          "issues",
		moveFixtureDecl(t, p, "RouteForTest"):    "api",
		moveFixtureDecl(t, p, "PickForTest"):     "api",
		moveFixtureDecl(t, p, "HolderSForTest"):  "api",
		moveFixtureDecl(t, p, "boot"):            "issues",
		moveFixtureDecl(t, p, "BootForTest"):     "api",
		moveFixtureDecl(t, p, "started,_"):       "api",
		moveFixtureDecl(t, p, "_"):               "api",
	}
	rw, err := newRewrite(p, l.fset, dest)
	if err != nil {
		t.Fatalf("plan rewrites: %v", err)
	}
	rw.ctx = l.ctx
	writeCensusFixture(t, root, censusFixtureFile, "")
	output, err := rw.prepare(root)
	if err != nil {
		t.Fatalf("prepare rewritten packages: %v", err)
	}
	kept := string(output[filepath.Join(root, "fixture.go")])
	lent := string(output[filepath.Join(root, "bridge_shared_testhooks.go")])
	if err := l.checkOutput(root, output); err != nil {
		t.Fatalf("type-check the forwarding closures: %v\nfixture.go:\n%s\nbridge_shared_testhooks.go:\n%s\nissues/fixture.go:\n%s", err, kept, lent, output[filepath.Join(root, "issues", "fixture.go")])
	}
	if !strings.Contains(kept, "issues.Part") || !strings.Contains(kept, "issues.Read") {
		t.Errorf("fixture.go does not name the exported types:\n%s", kept)
	}
	for _, text := range []string{"core.Route(", "issues.Pick(", "func(state *core.Server) *server", "issues.Boot(arg0)", ") (*server, error) {"} {
		if !strings.Contains(lent, text) {
			t.Errorf("bridge_shared_testhooks.go lacks %q:\n%s", text, lent)
		}
	}
}

// TestRequestTypeReportListsDecodedTypes lists the types that a request decodes into, through a
// decoding call, a route's Request and a request body's Type, and the types that they hold. A type
// that keeps its name and package, and a renamed type that no request decodes into, stay out.
func TestRequestTypeReportListsDecodedTypes(t *testing.T) {
	const path = "example.com/fixture/internal/dispatch/api"
	core, _ := loadMoveFixture(t, path+"/core", `package core

type Route struct {
	Request any
	Body    RequestBodyForAPI
}

type RequestBodyForAPI struct{ Type any }

type Other struct{ Type any }

func DecodeJSON(b []byte, v any) error { return nil }
`)
	const source = `package api

import "example.com/fixture/internal/dispatch/api/core"

type labelList []string

type createInput struct {
	Labels labelList
	Meta   *meta
}

type meta struct{ N int }

type routeInput struct{ A int }

type bodyInput struct{ B int }

type otherValue struct{ C int }

type kept struct{ D int }

type answer struct{ E int }

var routes = []core.Route{{Request: routeInput{}, Body: core.RequestBodyForAPI{Type: bodyInput{}}}}

var other = core.Other{Type: otherValue{}}

func create(b []byte) (createInput, error) {
	var in createInput
	err := core.DecodeJSON(b, &in)
	return in, err
}

func keep(b []byte) error {
	var k kept
	return core.DecodeJSON(b, &k)
}

func Answer() answer { return answer{} }
`
	l := loader{fset: token.NewFileSet(), ctx: build.Default, path: path}
	f, err := l.parse("fixture.go", []byte(source))
	if err != nil {
		t.Fatal(err)
	}
	p, errs := l.check(path, []*file{f}, fixtureImporter{path + "/core": core.types})
	if len(errs) != 0 {
		t.Fatalf("type-check api fixture: %v", errors.Join(errs...))
	}
	p.dir = t.TempDir()
	p.collect()
	dest := map[*decl]string{
		moveFixtureDecl(t, p, "labelList"):   "issues",
		moveFixtureDecl(t, p, "createInput"): "issues",
		moveFixtureDecl(t, p, "meta"):        "core",
		moveFixtureDecl(t, p, "routeInput"):  "documents",
		moveFixtureDecl(t, p, "bodyInput"):   "documents",
		moveFixtureDecl(t, p, "otherValue"):  "documents",
		moveFixtureDecl(t, p, "kept"):        "api",
		moveFixtureDecl(t, p, "answer"):      "issues",
		moveFixtureDecl(t, p, "routes"):      "api",
		moveFixtureDecl(t, p, "other"):       "api",
		moveFixtureDecl(t, p, "create"):      "api",
		moveFixtureDecl(t, p, "keep"):        "api",
		moveFixtureDecl(t, p, "Answer"):      "api",
	}
	rw, err := newRewrite(p, l.fset, dest)
	if err != nil {
		t.Fatalf("plan rewrites: %v", err)
	}
	want := []string{
		"request type: fixture.go:bodyInput goes to documents as BodyInput: the text bodyInput becomes BodyInput and api.bodyInput becomes documents.BodyInput",
		"request type: fixture.go:createInput goes to issues as CreateInput: the text createInput becomes CreateInput and api.createInput becomes issues.CreateInput",
		"request type: fixture.go:labelList goes to issues under its name: the text api.labelList becomes issues.labelList",
		"request type: fixture.go:meta goes to core as Meta: the text meta becomes Meta and api.meta becomes core.Meta",
		"request type: fixture.go:routeInput goes to documents as RouteInput: the text routeInput becomes RouteInput and api.routeInput becomes documents.RouteInput",
	}
	if got := rw.requestTypeReport(); !slices.Equal(got, want) {
		t.Errorf("request type report:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestMergeGoFileJoinsImportsAndDeclarations(t *testing.T) {
	const existing = `// Package core is shared.
package core

import "strings"

// Upper is kept.
func Upper(s string) string { return strings.ToUpper(s) }
`
	const added = `// Package core is shared.
package core

import (
	"strconv"
	"strings"
)

// Itoa joins.
func Itoa(n int) string { return strings.TrimSpace(strconv.Itoa(n)) }
`
	merged, err := mergeGoFile([]byte(existing), []byte(added))
	if err != nil {
		t.Fatal(err)
	}
	l := loader{fset: token.NewFileSet()}
	f, err := l.parse("merged.go", merged)
	if err != nil {
		t.Fatalf("parse merged file: %v\n%s", err, merged)
	}
	var imports []string
	for _, spec := range f.ast.Imports {
		imports = append(imports, importPath(spec))
	}
	slices.Sort(imports)
	if !slices.Equal(imports, []string{"strconv", "strings"}) {
		t.Errorf("merged imports = %v, want strconv and strings once each", imports)
	}
	for _, text := range []string{"// Upper is kept.", "// Itoa joins.", "func Itoa(n int) string"} {
		if !strings.Contains(string(merged), text) {
			t.Errorf("merged file lacks %q:\n%s", text, merged)
		}
	}
	if strings.Count(string(merged), "// Package core is shared.") != 1 {
		t.Errorf("merged file repeats the package comment:\n%s", merged)
	}
	if _, err := mergeGoFile([]byte(existing), []byte("package other\n")); err == nil {
		t.Error("merging a file of another package succeeded")
	}
}
