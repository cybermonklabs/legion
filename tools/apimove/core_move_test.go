package main

import (
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCoreStudyMovesServerMethodsIndependently(t *testing.T) {
	const table = "declaration\tfile\ttoday's package\tproposed package\treason\n" +
		"Server\tfixture.go\tapi/core\tapi/core\tkeep the shared receiver\n" +
		"Server.Value\tfixture.go\tapi/core\tapi/search/searchkit\tsearch owns the method\n" +
		"Server.Caller\tfixture.go\tapi/core\tapi/asks\tasks calls search\n"
	p, fset := loadMoveFixture(t, moveFixturePath+"/core", `package core
	type Server struct{ Count int }
	func (s *Server) Value() int { return s.Count }
	func (s *Server) Caller() int { return s.Value() + s.Kept() + s.Count }
	func (s *Server) Kept() int { return 2 }
	func Retained() int { return 7 }
	`)
	plan, warnings, err := planMovesWithDiagnostics(p, strings.NewReader(table), nil)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("plan: %v, warnings: %v", err, warnings)
	}
	for name, want := range map[string]string{
		"Server": "core", "Server.Value": "search/searchkit", "Server.Caller": "asks", "Retained": "core",
	} {
		if got := plan[moveFixtureDecl(t, p, name)]; got != want {
			t.Errorf("%s goes to %q, want %q", name, got, want)
		}
	}
	rw, err := newRewrite(p, fset, plan)
	if err != nil {
		t.Fatal(err)
	}
	if got := rw.packagePath("search/searchkit"); got != moveFixturePath+"/search/searchkit" {
		t.Fatalf("search kit imports as %q", got)
	}
	d := moveFixtureDecl(t, p, "Server.Caller")
	fragment, err := rw.fragment(d)
	if err != nil {
		t.Fatal(err)
	}
	out, err := renderFile(fset, d.file, "asks", []renderedDecl{fragment})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "(&searchkit.Server{Server: s.Server}).Value() + s.Server.Kept() + s.Server.Count") {
		t.Fatalf("moved caller did not unwrap its server:\n%s", out)
	}
}

func TestStudyKeepsBridgeAndTargetInTheirNamedPackages(t *testing.T) {
	const bridgeFile = "bridge_fixture_testhooks.go"
	const table = "declaration\tfile\ttoday's package\tproposed package\treason\n" +
		"Server.Value\tfixture.go\tapi/core\tapi/search/searchkit\tsearch method\n" +
		"ValueForTest\t" + bridgeFile + "\tapi/core\tapi/search/searchkit\tbridge to the search method\n" +
		"Shared\tfixture.go\tapi/core\tapi/core\tshared function\n" +
		"SharedForTest\t" + bridgeFile + "\tapi/core\tapi/search/searchkit\tbridge to shared code\n"
	l := &loader{fset: token.NewFileSet()}
	p := checkRefusalFixture(t, l, moveFixturePath+"/core", nil, `package core
	type Server struct{}
	func (s *Server) Value() int { return 7 }
	func Shared() int { return 3 }
	`, `package core
	func ValueForTest(s *Server) int { return s.Value() }
	var SharedForTest = Shared
	`)
	p.files[1].name = bridgeFile
	plan, warnings, err := planMovesWithDiagnostics(p, strings.NewReader(table), nil)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("plan: %v, warnings: %v", err, warnings)
	}
	for _, name := range []string{"Server.Value", "ValueForTest", "SharedForTest"} {
		if got := plan[moveFixtureDecl(t, p, name)]; got != "search/searchkit" {
			t.Errorf("%s goes to %q, want search/searchkit", name, got)
		}
	}
	if got := plan[moveFixtureDecl(t, p, "Shared")]; got != "core" {
		t.Errorf("Shared goes to %q, want core", got)
	}
}

func TestCoreImportPathKeepsSubjectsBesideCore(t *testing.T) {
	p, fset := loadMoveFixture(t, moveFixturePath+"/core", "package core\nfunc Helper() {}\n")
	rw, err := newRewrite(p, fset, map[*decl]string{p.decls[0]: "core/documents"})
	if err != nil {
		t.Fatal(err)
	}
	for dest, want := range map[string]string{
		"api": moveFixturePath, "core": moveFixturePath + "/core", "core/documents": moveFixturePath + "/core/documents",
		"issues/issuekit": moveFixturePath + "/issues/issuekit",
	} {
		if got := rw.packagePath(dest); got != want {
			t.Errorf("%s imports as %q, want %q", dest, got, want)
		}
	}
}

func TestCoreMoveAvoidsCollisionsInExistingNestedPackage(t *testing.T) {
	const declarations = "\nfunc Helper() {}\ntype Input struct { Number int }\nfunc (Input) Read() {}\n"
	p, fset := loadMoveFixture(t, moveFixturePath+"/core", "package core"+declarations)
	api := t.TempDir()
	p.dir = filepath.Join(api, "core")
	kit := filepath.Join(api, "issues", "issuekit")
	if err := os.MkdirAll(kit, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(kit, "existing.go"), []byte("package issuekit"+declarations), 0o644); err != nil {
		t.Fatal(err)
	}

	dest := map[*decl]string{}
	for _, d := range p.decls {
		dest[d] = "issues/issuekit"
	}
	rw, err := newRewrite(p, fset, dest)
	if err != nil {
		t.Fatal(err)
	}
	if got := rw.renamed(p.types.Scope().Lookup("Helper")); got != "HelperForAPI" {
		t.Fatalf("moved Helper has name %q, want HelperForAPI", got)
	}
	input := p.types.Scope().Lookup("Input")
	if got := rw.renamed(input); got != "InputForAPI" {
		t.Errorf("moved Input has name %q, want InputForAPI", got)
	}
	named := input.Type().(*types.Named)
	for _, obj := range []types.Object{named.Underlying().(*types.Struct).Field(0), named.Method(0)} {
		if got := rw.renamed(obj); got != obj.Name() {
			t.Errorf("moved Input.%s has name %q, want its original name", obj.Name(), got)
		}
	}
}

func TestStudyUsesTypedDependenciesForAnonymousPlacements(t *testing.T) {
	const table = "declaration\tfile\ttoday's package\tproposed package\treason\n" +
		"_\tfixture.go\tapi\tapi/checks\tchecks registration\n" +
		"_\tfixture.go\tapi\tapi/issues\tissues registration\n" +
		"issue\tfixture.go\tapi\tapi/issues\towner\n" +
		"check\tfixture.go\tapi\tapi/checks\towner\n"
	p, _ := loadMoveFixture(t, moveFixturePath, `package api
	var _ = issue()
	var _ = check()
	func issue() int { return 1 }
	func check() int { return 2 }
	`)
	plan, warnings, err := planMovesWithDiagnostics(p, strings.NewReader(table), nil)
	if err != nil || len(warnings) != 0 {
		t.Fatalf("plan: %v, warnings: %v", err, warnings)
	}
	if first, second := plan[p.decls[0]], plan[p.decls[1]]; first != "issues" || second != "checks" {
		t.Fatalf("registered in source order at %s, %s; want issues, checks", first, second)
	}
}

func TestCoreMovePreservesRetainedMethodExpressionReceiver(t *testing.T) {
	p, fset := loadMoveFixture(t, moveFixturePath+"/core", `package core
	type Server struct{}
	type Promoted struct{ *Server }
	func (*Server) Kept() {}
	func (*Server) Moved() {}
	var keep = (*Promoted).Kept
	var move = (*Promoted).Moved
	`)
	dest := map[*decl]string{}
	for _, d := range p.decls {
		dest[d] = "core"
	}
	dest[moveFixtureDecl(t, p, "Server.Moved")] = "core/documents"
	rw, err := newRewrite(p, fset, dest)
	if err != nil {
		t.Fatal(err)
	}
	kept, err := rw.fragment(moveFixtureDecl(t, p, "keep"))
	if err != nil || len(kept.edits) != 0 {
		t.Fatalf("kept method expression: edits = %v, error = %v", kept.edits, err)
	}
	if _, err := rw.fragment(moveFixtureDecl(t, p, "move")); err == nil || !strings.Contains(err.Error(), "promoted method expression Moved") {
		t.Fatalf("moved method expression error = %v, want diagnostic for promoted receiver", err)
	}
}

func TestCoreMoveToRootKeepsUnrelatedLocalSelectors(t *testing.T) {
	p, fset := loadMoveFixture(t, moveFixturePath+"/core", `package core
	type Server struct{}
	func (*Server) Value() int {
		value := struct{ Count int }{7}
		return value.Count
	}
	`)
	method := moveFixtureDecl(t, p, "Server.Value")
	rw, err := newRewrite(p, fset, map[*decl]string{p.decls[0]: "core", method: "api"})
	if err != nil {
		t.Fatal(err)
	}
	fragment, err := rw.fragment(method)
	if err != nil {
		t.Fatal(err)
	}
	out, err := renderFile(fset, method.file, "api", []renderedDecl{fragment})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "func (*server) Value()") || !strings.Contains(string(out), "return value.Count") {
		t.Fatalf("unexpected moved method:\n%s", out)
	}
}

func TestCoreMoveRendersSameNamedDestinationImportsInOneFile(t *testing.T) {
	p, fset := loadMoveFixture(t, moveFixturePath+"/core", `package core
	func CoreRead() int { return 1 }
	func SubjectRead() int { return 2 }
	func First() int { return CoreRead() }
	func Second() int { return SubjectRead() }
	`)
	byName := map[string]string{"CoreRead": "core/documents", "SubjectRead": "documents", "First": "legion", "Second": "legion"}
	dest := map[*decl]string{}
	for _, d := range p.decls {
		dest[d] = byName[d.name()]
	}
	rw, err := newRewrite(p, fset, dest)
	if err != nil {
		t.Fatal(err)
	}
	var fragments []renderedDecl
	for _, name := range []string{"First", "Second"} {
		part, err := rw.fragment(moveFixtureDecl(t, p, name))
		if err != nil {
			t.Fatal(err)
		}
		fragments = append(fragments, part)
	}
	out, err := renderFile(fset, p.files[0], "legion", fragments)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"coreDocuments.CoreRead()", "apidocuments.SubjectRead()"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("moved file lacks %q:\n%s", want, out)
		}
	}
}

func TestCoreMoveSeparatesGeneratedImportAliasesInOneFile(t *testing.T) {
	t.Setenv("GOWORK", "off")
	const core = "internal/dispatch/api/core"
	const placement = "declaration\tfile\ttoday's package\tproposed package\treason\n" +
		"CoreRead\tfixture.go\tapi/core\tapi/core/documents\tcore document read\n" +
		"SubjectRead\tfixture.go\tapi/core\tapi/documents\tdocuments read\n" +
		"SearchRead\tfixture.go\tapi/core\tapi/search/apidocuments\tsearch read\n" +
		"First\tfixture.go\tapi/core\tapi/legion\tlegion caller\n" +
		"Second\tfixture.go\tapi/core\tapi/legion\tlegion caller\n"
	dir := t.TempDir()
	root := filepath.Join(dir, core)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, source := range map[string]string{
		"go.mod": "module example.com/fixture\n\ngo 1.23\n",
		core + "/fixture.go": `package core
func CoreRead() int { return 1 }
func SubjectRead() int { return 2 }
func SearchRead() string { return "search" }
func First() int { return SubjectRead() }
func Second() string { return SearchRead() }
func Kept() {}
`,
		"placement.tsv": placement,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var diagnostics strings.Builder
	if err := run([]string{"-api", root, "-placement", filepath.Join(dir, "placement.tsv"),
		"-mapping", filepath.Join(dir, "mapping.tsv"), "-apply"}, &diagnostics); err != nil {
		t.Fatalf("apply: %v\n%s", err, &diagnostics)
	}
	out, err := os.ReadFile(filepath.Join(dir, "internal/dispatch/api/legion", "fixture.go"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/api/documents\"", "/api/search/apidocuments\""} {
		if !strings.Contains(string(out), path) {
			t.Errorf("moved file lacks import ending in %q:\n%s", path, out)
		}
	}
}
