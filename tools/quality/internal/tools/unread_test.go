package tools

//ci:reads .golangci.yml TestIntegrationGolangciRunsPastAnUnreadFileAndNamesIt, TestGolangciUnreadNamesAChangedFileTheDefaultTagsLeaveOut, TestIntegrationGolangciTagOnlyPackageIsPartialAndKeepsFindings, TestIntegrationGolangciIgnoresCallerGoFlags, TestIntegrationGolangciTypecheckStaysFailed, TestGolangciInventoryDropsATagOnlyPackageAndNamesItsFiles and TestGolangciInventoryProbesAChangedTagOnlyDirectoryUnderAWildcard put the repository's golangci-lint configuration at ../../../../.golangci.yml in their temporary module

import (
	"context"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// TestTscUnlistedNamesAChangedFileInNoProgram: a changed file that no program's list holds is a
// file tsc never reads, so the plan names it rather than reading the rest as clean.
func TestTscUnlistedNamesAChangedFileInNoProgram(t *testing.T) {
	lists := map[string][]string{
		"packages/a/tsconfig.json": {"/root/packages/a/src/x.ts", "/root/node_modules/typescript/lib/lib.d.ts"},
	}
	got := tscUnlisted(lists, "/root", []string{"packages/a/src/x.ts", "scripts/loose.ts", "packages/b/y.mjs"})
	if want := []string{"packages/b/y.mjs", "scripts/loose.ts"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("tscUnlisted = %v, want %v", got, want)
	}
	if got := tscUnlisted(lists, "/root", []string{"packages/a/src/x.ts"}); len(got) != 0 {
		t.Fatalf("tscUnlisted of a listed file = %v, want none", got)
	}
}

// TestTscListParseRefusesACutCapture: a list cut inside a line, or empty, is refused, never read
// as a shorter list of files.
func TestTscListParseRefusesACutCapture(t *testing.T) {
	full := "/r/node_modules/typescript/lib/lib.es5.d.ts\n/r/packages/a/src/x.ts\n"
	files, err := tscListParse([]byte(full))
	if err != nil || !reflect.DeepEqual(files, []string{"/r/node_modules/typescript/lib/lib.es5.d.ts", "/r/packages/a/src/x.ts"}) {
		t.Fatalf("tscListParse(full) = %v, %v", files, err)
	}
	for _, cut := range []string{full[:len(full)-1], full[:30], ""} {
		if _, err := tscListParse([]byte(cut)); err == nil {
			t.Errorf("tscListParse(%q) gave no error: a cut capture read as a list", cut)
		}
	}
}

// emptySide is a side whose tree holds nothing: the base of a report against the empty tree.
// PATH holds no program, so a run that tried to install or run a tool would fail.
func emptySide(t *testing.T) run.Side {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
	return run.Side{Name: "base", Root: t.TempDir()}
}

func TestTscOnASideWithNoProgramInstallsNothing(t *testing.T) {
	side := emptySide(t)
	res, err := NewTsc().Run(context.Background(), run.Env{HeadRoot: t.TempDir(), Temp: t.TempDir(), Cache: t.TempDir()}, side, run.Plan{Pin: "5.9.3", Units: []string{"packages/a/tsconfig.json"}, Whole: true})
	if err != nil {
		t.Fatalf("Run on a side with no program: %v", err)
	}
	if res.Inputs != 0 || res.Version != "5.9.3" || len(res.Findings) != 0 {
		t.Fatalf("Run = %+v, want 0 inputs at the pin and no finding", res)
	}
}

func TestDepcruiseAndKnipOnASideWithNoPackageInstallNothing(t *testing.T) {
	side := emptySide(t)
	for _, tool := range []run.Tool{NewDepcruise(), NewKnip()} {
		plan, err := tool.Plan(context.Background(), run.Env{}, nil, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		res, err := tool.Run(context.Background(), run.Env{HeadRoot: t.TempDir(), Temp: t.TempDir(), Cache: t.TempDir()}, side, plan)
		if err != nil {
			t.Fatalf("%s on a side with no package.json: %v", tool.Name(), err)
		}
		if res.Inputs != 0 || res.Version != plan.Pin || plan.Pin == "" || len(res.Findings) != 0 {
			t.Fatalf("%s = %+v, want 0 inputs at the pin %q and no finding", tool.Name(), res, plan.Pin)
		}
	}
}

// golangciTaggedFixture is a module whose package p has one file only the e2e tag builds, and a
// head that edits that file alone.
func golangciTaggedFixture(t *testing.T) (env run.Env, repo, tagged string) {
	t.Helper()
	config, err := os.ReadFile(filepath.Join("..", "..", "..", "..", ".golangci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	tagged = "app/p/p_e2e_test.go"
	repo = testgit.Init(t, map[string]string{
		".gitattributes": golangciAttributes,
		".golangci.yml":  string(config),
		"app/go.mod":     golangciGoMod("example.com/app"),
		"app/p/p.go":     "package p\n\n// Name is the package's name.\nfunc Name() string { return \"p\" }\n",
		tagged:           "//go:build e2e\n\npackage p\n\nimport \"testing\"\n\nfunc TestName(t *testing.T) {}\n",
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	head := testgit.Commit(t, repo, map[string]string{tagged: "//go:build e2e\n\npackage p\n\nimport \"testing\"\n\nfunc TestName(t *testing.T) { _ = Name() }\n"}, nil, "edit the e2e test")
	return golangciTestEnv(t, repo, base, head), repo, tagged
}

// TestIntegrationGolangciRunsPastAnUnreadFileAndNamesIt: the package still lints under the
// default tags, and the side names the file it left out, for a PARTIAL row.
func TestIntegrationGolangciRunsPastAnUnreadFileAndNamesIt(t *testing.T) {
	requireTools(t, "go", "git")
	env, repo, tagged := golangciTaggedFixture(t)
	env.Cache = integrationCache(t)
	tool := NewGolangci()
	plan, err := tool.Plan(context.Background(), env, nil, []string{tagged}, false)
	if err != nil {
		t.Fatal(err)
	}
	res, err := tool.Run(context.Background(), env, run.Side{Name: "head", Root: repo, Files: []string{tagged}}, plan)
	if err != nil {
		t.Fatalf("Run = %v, want a result that names the unread file", err)
	}
	if res.Inputs != 1 || !reflect.DeepEqual(res.Unread, []string{tagged}) {
		t.Fatalf("Run = %+v, want 1 input and Unread [%s]", res, tagged)
	}
}

// The module app of the rows whose change holds Go that the default build tags do not load.
const (
	// golangciProgram is the program cmd/tidy. golangciChecked checks the error os.Remove returns,
	// and golangciDropped drops it, which is one errcheck finding at line 6.
	golangciProgram = "app/cmd/tidy/main.go"
	golangciChecked = "package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\nfunc main() {\n\tif err := os.Remove(\"scratch.txt\"); err != nil {\n\t\tfmt.Println(err)\n\t}\n}\n"
	golangciDropped = "package main\n\nimport \"os\"\n\nfunc main() {\n\tos.Remove(\"scratch.txt\")\n}\n"
	// golangciTagOnly is the one file of the package tagged, and golangciTaggedProgram a test file
	// of the program: only the e2e tag builds either.
	golangciTagOnly       = "app/tagged/only_test.go"
	golangciTaggedProgram = "app/cmd/tidy/main_e2e_test.go"
)

// golangciE2E is a test file of the package pkg that only the e2e tag builds, whose one test
// holds body.
func golangciE2E(pkg, body string) string {
	return "//go:build e2e\n\npackage " + pkg + "\n\nimport \"testing\"\n\nfunc TestTagged(t *testing.T) {" + body + "}\n"
}

// golangciChanged is a repository whose module app holds base's files at one commit and head's
// over them at the next, with the Env of a report over the two as `quality report` builds it:
// the base in a worktree of its own, and golangci-lint's configuration, the repository's, read
// from there. It returns the change too: each file of head, modified.
func golangciChanged(t *testing.T, base, head map[string]string) (run.Env, []gitx.Change) {
	t.Helper()
	config, err := os.ReadFile(filepath.Join("..", "..", "..", "..", ".golangci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		".gitattributes": golangciAttributes,
		".golangci.yml":  string(config),
		"app/go.mod":     golangciGoMod("example.com/app"),
	}
	maps.Copy(files, base)
	repo := testgit.Init(t, files)
	baseRev := testgit.Git(t, repo, "rev-parse", "HEAD")
	headRev := testgit.Commit(t, repo, head, nil, "the change")
	baseRoot := filepath.Join(t.TempDir(), "base")
	testgit.Git(t, repo, "worktree", "add", "--detach", baseRoot, baseRev)
	env := golangciTestEnv(t, repo, baseRev, headRev)
	env.BaseRoot = baseRoot
	env.ConfigSource = configIn(baseRoot)
	var changes []gitx.Change
	for _, p := range slices.Sorted(maps.Keys(head)) {
		changes = append(changes, gitx.Change{Status: 'M', Path: p})
	}
	return env, changes
}

// golangciTagOnlyChange is a change that drops the error of os.Remove in the program and edits
// the one file of the package tagged, which the default build tags leave out whole. With
// module, it changes the module's go.mod too, which selects the whole module.
func golangciTagOnlyChange(t *testing.T, module bool) (run.Env, []gitx.Change) {
	t.Helper()
	head := map[string]string{golangciProgram: golangciDropped, golangciTagOnly: golangciE2E("tagged", " t.Log(\"tagged\") ")}
	if module {
		head["app/go.mod"] = golangciGoMod("example.com/app") + "\n// A comment is a change to the module's file.\n"
	}
	return golangciChanged(t, map[string]string{golangciProgram: golangciChecked, golangciTagOnly: golangciE2E("tagged", "")}, head)
}

// golangciRequirePartial fails the test unless row is PARTIAL: golangci-lint read one package
// pattern on each side, the program's, and found the errcheck finding of golangciDropped there
// as the change's one new finding, and the row names unread as the files it did not read.
func golangciRequirePartial(t *testing.T, row run.Row, unread ...string) {
	t.Helper()
	if row.Status != run.StatusPartial {
		t.Fatalf("status = %s (%s), want %s", row.Status, row.Reason, run.StatusPartial)
	}
	if row.Inputs != [2]int{1, 1} || !reflect.DeepEqual(row.Unread, unread) {
		t.Fatalf("inputs = %v and Unread = %v, want the program's package alone on each side and Unread %v", row.Inputs, row.Unread, unread)
	}
	if len(row.Delta.New) != 1 || len(row.Delta.Fixed) != 0 || len(row.Delta.Unchanged) != 0 {
		t.Fatalf("findings = %+v, want the one new errcheck finding of %s", row.Delta, golangciProgram)
	}
	got := row.Delta.New[0]
	got.Anchor = ""
	want := diag.Finding{Tool: census.Golangci, Rule: "errcheck", Path: golangciProgram, Line: 6, Message: "Error return value of `os.Remove` is not checked"}
	if got != want {
		t.Fatalf("new finding = %+v\nwant %+v", got, want)
	}
}

// TestIntegrationGolangciTagOnlyPackageIsPartialAndKeepsFindings: golangci-lint loads no package
// whose every file needs a build tag, so the report gives it the program's package alone, keeps
// that package's finding, and names the tag-only package's changed file as not read. It does the
// same when the change selects the whole module, whose pattern lists no such package.
func TestIntegrationGolangciTagOnlyPackageIsPartialAndKeepsFindings(t *testing.T) {
	requireTools(t, "go", "git")
	for name, module := range map[string]bool{"its package is selected": false, "its whole module is selected": true} {
		t.Run(name, func(t *testing.T) {
			env, changes := golangciTagOnlyChange(t, module)
			env.Cache = integrationCache(t)
			golangciRequirePartial(t, run.Execute(context.Background(), NewGolangci(), env, changes), golangciTagOnly)
		})
	}
}

// TestIntegrationGolangciIgnoresCallerGoFlags: the report reads Go under the default build tags
// whatever GOFLAGS its caller holds. The program's e2e test file holds a type error, so a
// golangci-lint that took -tags=e2e from the caller could not type-check the program's package,
// and a go list that took it would not report the file as left out.
func TestIntegrationGolangciIgnoresCallerGoFlags(t *testing.T) {
	requireTools(t, "go", "git")
	env, changes := golangciChanged(t,
		map[string]string{golangciProgram: golangciChecked, golangciTaggedProgram: golangciE2E("main", "")},
		map[string]string{golangciProgram: golangciDropped, golangciTaggedProgram: golangciE2E("main", "\n\tvar count int = \"three\"\n\tt.Log(count)\n")})
	env.Cache = integrationCache(t)
	t.Setenv("GOFLAGS", "-tags=e2e")
	golangciRequirePartial(t, run.Execute(context.Background(), NewGolangci(), env, changes), golangciTaggedProgram)
}

// TestIntegrationGolangciTypecheckStaysFailed: a type error in a package the default build tags
// load is a FAILED row, never a PARTIAL one, though the change also holds a file those tags
// leave out.
func TestIntegrationGolangciTypecheckStaysFailed(t *testing.T) {
	requireTools(t, "go", "git")
	env, changes := golangciChanged(t,
		map[string]string{golangciProgram: golangciChecked, golangciTaggedProgram: golangciE2E("main", "")},
		map[string]string{
			golangciProgram:       "package main\n\nimport \"fmt\"\n\nfunc main() {\n\tvar count int = \"three\"\n\tfmt.Println(count)\n}\n",
			golangciTaggedProgram: golangciE2E("main", " t.Log(\"tidy\") "),
		})
	env.Cache = integrationCache(t)
	row := run.Execute(context.Background(), NewGolangci(), env, changes)
	if row.Status != run.StatusFailed {
		t.Fatalf("status = %s (%s), want %s: golangci-lint cannot type-check %s", row.Status, row.Reason, run.StatusFailed, golangciProgram)
	}
	for _, part := range []string{"head: ", golangciProgram, `cannot use "three"`} {
		if !strings.Contains(row.Reason, part) {
			t.Errorf("reason %q does not name %q", row.Reason, part)
		}
	}
}
