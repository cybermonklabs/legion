package main

import (
	"errors"
	"go/build"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const fixtureModule = "example.com/fixture"

// fixtureTree is a module on disk whose packages the test type-checks from source, each after the
// ones that it imports.
type fixtureTree struct {
	dir      string
	fset     *token.FileSet
	packages fixtureImporter
}

func newFixtureTree(t *testing.T) *fixtureTree {
	return &fixtureTree{dir: t.TempDir(), fset: token.NewFileSet(), packages: fixtureImporter{}}
}

func (tree *fixtureTree) add(t *testing.T, dir, source string) *pkg {
	t.Helper()
	path := fixtureModule + "/" + dir
	filename := filepath.Join(tree.dir, filepath.FromSlash(dir), "fixture.go")
	if err := os.MkdirAll(filepath.Dir(filename), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filename, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	l := loader{fset: tree.fset}
	f, err := l.parse("fixture.go", []byte(source))
	if err != nil {
		t.Fatalf("parse %s: %v", path, err)
	}
	p, faults := l.check(path, []*file{f}, tree.packages)
	if len(faults) != 0 {
		t.Fatalf("type-check %s: %v", path, errors.Join(faults...))
	}
	p.dir = filepath.Dir(filename)
	p.collect()
	tree.packages[path] = p.types
	return p
}

const coreFixture = `package core

import "example.com/fixture/internal/dispatch/apirefusal"

type Server struct{ N int }

type Hit struct{ N int }

func (s *Server) Reads() bool { return s.N > 0 }

func (s *Server) Search(limit int) []Hit { return s.fill(make([]Hit, limit)) }

func (s *Server) fill(hits []Hit) []Hit { return hits }

func Rank(h Hit) int { return h.N }

func Shown(h Hit) bool { return Rank(h) > 0 }

func Limit(s *Server) int { return s.N }

func (s *Server) Bounded() []Hit { return s.Search(Limit(s)) }

func (s *Server) Count() int { return len(s.Search(2)) }

type note struct{ N int }

func (s *Server) Notes() []note { return nil }

func WriteError(code int) {}

func (s *Server) RefuseSearch(code int) { WriteError(code) }

func init() {
	apirefusal.Forwards(
		WriteError,
		(*Server).RefuseSearch,
	)
}
`

const coreFixturePlacements = `file	name	package
fixture.go	Server.Reads	core
fixture.go	Limit	core
fixture.go	WriteError	core
fixture.go	Hit	search/searchkit
fixture.go	Server.Search	search/searchkit
fixture.go	Server.fill	search/searchkit
fixture.go	Server.Bounded	search/searchkit
fixture.go	note	search/searchkit
fixture.go	Server.Notes	search/searchkit
fixture.go	Rank	search/searchkit
fixture.go	Server.RefuseSearch	search/searchkit
fixture.go	Server.Count	documents
`

// TestMoveOutOfCore moves declarations of core to a package below it and to a subject, and rewrites
// the packages that use them.
func TestMoveOutOfCore(t *testing.T) {
	const refusalsFixture = "package apirefusal\n\nfunc Forwards(functions ...any) {}\n"
	tree := newFixtureTree(t)
	refusals := tree.add(t, "internal/dispatch/apirefusal", refusalsFixture)
	p := tree.add(t, "internal/dispatch/api/core", coreFixture)
	plan, warnings, err := planMovesWithDiagnostics(p, strings.NewReader(coreFixturePlacements), []string{"search/searchkit", "documents"})
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	if want := []string{"declaration without a row goes to search/searchkit by its uses: fixture.go:Shown"}; !slices.Equal(warnings, want) {
		t.Errorf("warnings = %q, want %q", warnings, want)
	}
	for name, want := range map[string]string{
		"Server": "core", "Limit": "core", "Server.Reads": "core", "Server.Search": "search/searchkit", "Shown": "search/searchkit",
		"Server.Count": "documents",
	} {
		if got := plan[moveFixtureDecl(t, p, name)]; got != want {
			t.Errorf("%s goes to %s, want %s", name, got, want)
		}
	}
	rw, err := newRewrite(p, tree.fset, plan)
	if err != nil {
		t.Fatalf("plan rewrites: %v", err)
	}
	rw.ctx = build.Default

	// A caller reads core from export data, so its core is another object than the one that moves.
	tree.add(t, "internal/dispatch/api/core", coreFixture)
	callers := map[string]struct {
		source string
		want   []string
	}{
		"internal/dispatch/api/issues": {`package issues

import "example.com/fixture/internal/dispatch/api/core"

type Server struct{ *core.Server }

type holder struct{ server *core.Server }

func (s *Server) Found() int { return core.Rank(s.Search(1)[0]) }

func (s *Server) Asks() bool { return s.Reads() }

func listed(h holder) int { return len(h.server.Search(2)) }

func wrapped(s *core.Server) int { return len((&Server{Server: s}).Search(3)) }

func later(s *Server) func(int) []core.Hit { return s.Search }

var bound = (*core.Server).Search

var noted = (*core.Server).Notes
`, []string{
			"return searchkit.Rank(searchkit.Of(s.Server).Search(1)[0])",
			"return s.Reads()",
			"len(searchkit.Of(h.server).Search(2))",
			"len(searchkit.Of(s).Search(3))",
			"[]searchkit.Hit { return searchkit.Of(s.Server).Search }",
			"var bound = func(s *core.Server, limit int) []searchkit.Hit { return searchkit.Of(s).Search(limit) }",
			"var noted = func(s *core.Server) []searchkit.Note { return searchkit.Of(s).Notes() }",
		}},
		"internal/dispatch/api/graph": {`package graph

import "example.com/fixture/internal/dispatch/api/core"

func Listed(searchkit int, s *core.Server) int { return searchkit + len(s.Search(4)) + s.Count() }
`, []string{
			`apisearchkit "example.com/fixture/internal/dispatch/api/search/searchkit"`,
			"return searchkit + len(apisearchkit.Of(s).Search(4)) + documents.Of(s).Count()",
		}},
		"internal/dispatch/app": {`package app

import "example.com/fixture/internal/dispatch/api/core"

func Rank() int { return core.Rank(core.Hit{N: 1}) }
`, []string{"return searchkit.Rank(searchkit.Hit{N: 1})"}},
	}
	rw.callers = fileChanges{}
	for dir, test := range callers {
		c := tree.add(t, dir, test.source)
		caller := &callerPackage{path: c.path, types: c.types, info: c.info}
		text, err := rw.callerText(caller, c.files[0].ast, []byte(test.source))
		if err != nil {
			t.Fatalf("rewrite %s: %v", dir, err)
		}
		for _, want := range test.want {
			if !strings.Contains(string(text), want) {
				t.Errorf("%s lacks %q:\n%s", dir, want, text)
			}
		}
		rw.callers[filepath.Join(c.dir, "fixture.go")] = text
	}
	if text := string(rw.callers[filepath.Join(tree.dir, "internal/dispatch/app/fixture.go")]); strings.Contains(text, "api/core\"") {
		t.Errorf("app imports core with no use of it:\n%s", text)
	}

	root := p.apiDir()
	writeCensusFixture(t, root, censusFixtureFile, "")
	output, err := rw.prepare(root)
	if err != nil {
		t.Fatalf("prepare rewritten packages: %v", err)
	}
	// The fixture has no export data, so the check reads each package from its text.
	unread := map[string]string{}
	for path := range tree.packages {
		unread[path] = "none"
	}
	output[filepath.Join(refusals.dir, "fixture.go")] = []byte(refusalsFixture)
	l := loader{fset: tree.fset, ctx: build.Default, path: p.path, dir: p.dir, module: true, exports: unread}
	if err := l.checkOutput(root, output); err != nil {
		t.Fatalf("type-check the module after the move: %v", err)
	}
	for file, want := range map[string][]string{
		"search/searchkit/fixture.go": {
			"package searchkit", "func (s *Server) Search(limit int) []Hit { return s.fill(make([]Hit, limit)) }",
			"return s.Search(core.Limit(s.Server))", "core.WriteError(code)",
			"apirefusal.Forwards(\n\t\t(*Server).RefuseSearch,\n\t)",
		},
		"search/searchkit/server_embedding.go": {"package searchkit", "func Of(s *core.Server) *Server"},
		"documents/fixture.go":                 {"package documents", "return len(searchkit.Of(s.Server).Search(2))"},
		"core/fixture.go":                      {"func (s *Server) Reads() bool", "apirefusal.Forwards(\n\t\tWriteError,\n\t)"},
	} {
		got := string(output[filepath.Join(root, file)])
		for _, text := range want {
			if !strings.Contains(got, text) {
				t.Errorf("%s lacks %q:\n%s", file, text, got)
			}
		}
	}
	if got := string(output[filepath.Join(root, "documents", "fixture.go")]); strings.Contains(got, "apirefusal") {
		t.Errorf("documents lists no function for apirefusal, but names it:\n%s", got)
	}
}

// TestMovedTypeKeepsTheNamesOfItsMembers covers a type that moves beside another of its name: it
// takes a suffix, and its fields and methods keep the names that other packages use.
func TestMovedTypeKeepsTheNamesOfItsMembers(t *testing.T) {
	tree := newFixtureTree(t)
	p := tree.add(t, "internal/dispatch/api/core", "package core\n\ntype Risk struct{ Number int }\n\nfunc (r Risk) Low() bool { return r.Number < 2 }\n")
	const source = `package documents

import "example.com/fixture/internal/dispatch/api/core"

type Risk struct{ Number int }

func (r Risk) Low() bool { return core.Risk{Number: r.Number}.Low() }
`
	c := tree.add(t, "internal/dispatch/api/documents", source)
	rw, err := newRewrite(p, tree.fset, map[*decl]string{
		moveFixtureDecl(t, p, "Risk"): "documents", moveFixtureDecl(t, p, "Risk.Low"): "documents",
	})
	if err != nil {
		t.Fatalf("plan rewrites: %v", err)
	}
	text, err := rw.callerText(&callerPackage{path: c.path, types: c.types, info: c.info}, c.files[0].ast, []byte(source))
	if err != nil {
		t.Fatalf("rewrite documents: %v", err)
	}
	const want = "return RiskForAPI{Number: r.Number}.Low()"
	if !strings.Contains(string(text), want) {
		t.Errorf("documents lacks %q:\n%s", want, text)
	}
	for _, name := range []string{"Number", "Low"} {
		member, _, _ := types.LookupFieldOrMethod(p.types.Scope().Lookup("Risk").Type(), true, p.types, name)
		if got := rw.renamed(member); got != name {
			t.Errorf("Risk.%s is written as %s", name, got)
		}
	}
}

// TestCheckOutputReadsTheWholeModule covers a package that the move leaves as it is although it uses
// a name that is gone.
func TestCheckOutputReadsTheWholeModule(t *testing.T) {
	tree := newFixtureTree(t)
	p := tree.add(t, "internal/dispatch/api/core", "package core\n\ntype Hit struct{ N int }\n")
	tree.add(t, "tool", "package tool\n\nimport \""+p.path+"\"\n\nvar Best = core.Hit{N: 1}\n")
	root := p.apiDir()
	output := fileChanges{
		filepath.Join(p.dir, "fixture.go"):                 []byte("package core\n"),
		filepath.Join(root, "search", "kit", "fixture.go"): []byte("package kit\n\ntype Hit struct{ N int }\n"),
	}
	l := loader{fset: tree.fset, ctx: build.Default, path: p.path, dir: p.dir, module: true, exports: map[string]string{fixtureModule + "/tool": ""}}
	if err := l.checkOutput(root, output); err == nil || !strings.Contains(err.Error(), "core.Hit") {
		t.Errorf("a package that names a type which left core passed the check: err = %v", err)
	}
}

// TestInsideTestsFollowWhatTheyName covers a test in the package itself: its file goes whole to the
// highest package that holds a name of it, or stays.
func TestInsideTestsFollowWhatTheyName(t *testing.T) {
	const path = fixtureModule + "/internal/dispatch/api/core"
	sources := map[string]string{
		"fixture.go":      "package core\n\nfunc rank() int { return 1 }\n\nfunc shared() int { return 2 }\n",
		"rank_test.go":    "package core\n\nvar wanted = helper() + shared()\n\nfunc helper() int { return rank() }\n",
		"shared_test.go":  "package core\n\nvar both = shared()\n",
		"nothing_test.go": "package core\n\nconst alone = 1\n",
	}
	l := loader{fset: token.NewFileSet()}
	var files []*file
	for _, name := range sorted(sources) {
		f, err := l.parse(name, []byte(sources[name]))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	p, faults := l.check(path, files, nil)
	if len(faults) != 0 {
		t.Fatal(errors.Join(faults...))
	}
	p.collect()
	const placements = "file\tname\tpackage\nfixture.go\trank\tdocuments\nfixture.go\tshared\tcore\n"
	plan, _, err := planMovesWithDiagnostics(p, strings.NewReader(placements), []string{"documents"})
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{"wanted": "documents", "helper": "documents", "both": "core", "alone": "core"} {
		if got := plan[moveFixtureDecl(t, p, name)]; got != want {
			t.Errorf("%s goes to %s, want %s", name, got, want)
		}
	}
}
