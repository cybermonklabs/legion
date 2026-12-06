package tools

//ci:reads .golangci.yml TestIntegrationGolangciRunsPastAnUnreadFileAndNamesIt and TestGolangciUnreadNamesAChangedFileTheDefaultTagsLeaveOut put the repository's golangci-lint configuration at ../../../../.golangci.yml in their temporary module

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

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

// TestGolangciUnreadNamesAChangedFileTheDefaultTagsLeaveOut: golangci-lint loads packages with
// the default build tags, so a changed file whose constraint needs a tag is never linted.
func TestGolangciUnreadNamesAChangedFileTheDefaultTagsLeaveOut(t *testing.T) {
	env, repo, tagged := golangciTaggedFixture(t)
	side := run.Side{Name: "head", Root: repo, Files: []string{tagged}}
	plan, err := NewGolangci().Plan(context.Background(), env, nil, side.Files, false)
	if err != nil {
		t.Fatal(err)
	}
	calls, err := golangciCalls(context.Background(), env, side, plan.Units)
	if err != nil {
		t.Fatal(err)
	}
	_, unread, err := golangciFilterCalls(context.Background(), repo, side.Files, calls)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(unread, []string{tagged}) {
		t.Fatalf("unread = %v, want [%s]", unread, tagged)
	}
}

// TestGolangciSkipsAPackageTheDefaultTagsLeaveOut checks that golangci-lint gets only the
// untagged package's pattern and the tagged package's changed file is unread.
func TestGolangciSkipsAPackageTheDefaultTagsLeaveOut(t *testing.T) {
	const tagged = "app/smoke/smoke.go"
	const untagged = "app/p/p.go"
	repo := testgit.Init(t, map[string]string{
		".gitattributes": golangciAttributes,
		"app/go.mod":     golangciGoMod("example.com/app"),
		tagged:           "//go:build smoke\n\npackage smoke\n",
		untagged:         "package p\n",
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	head := testgit.Commit(t, repo, map[string]string{
		tagged:   "//go:build smoke\n\npackage smoke\n\nconst smoke = true\n",
		untagged: "package p\n\nconst p = true\n",
	}, nil, "edit both packages")
	ageGolangciFixtureFiles(t, repo, tagged, untagged)
	env := golangciTestEnv(t, repo, base, head)
	side := run.Side{Name: "head", Root: repo, Files: []string{tagged, untagged}}
	ctx := context.Background()
	plan, err := NewGolangci().Plan(ctx, env, nil, side.Files, false)
	if err != nil {
		t.Fatal(err)
	}
	calls, err := golangciCalls(ctx, env, side, plan.Units)
	if err != nil {
		t.Fatal(err)
	}
	calls, unread, err := golangciFilterCalls(ctx, repo, side.Files, calls)
	if err != nil {
		t.Fatal(err)
	}
	if want := []golangciCall{{Module: "app", Patterns: []string{"./p"}, GoWork: "off"}}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("golangci-lint calls = %+v, want %+v", calls, want)
	}
	if !reflect.DeepEqual(unread, []string{tagged}) {
		t.Fatalf("unread = %v, want [%s]", unread, tagged)
	}
}

// TestGolangciKeepsAPackageWithAnInvalidBuildConstraint checks that golangci-lint gets the
// package even if the Go module index stops before listing a buildable file.
func TestGolangciKeepsAPackageWithAnInvalidBuildConstraint(t *testing.T) {
	t.Setenv("GODEBUG", "goindex=1")
	for _, tc := range []struct {
		name      string
		tagged    string
		invalid   string
		buildable string
	}{
		{name: "tests-only", tagged: "a_test.go", invalid: "b_test.go"},
		{name: "buildable-file", tagged: "a.go", invalid: "b.go", buildable: "c.go"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const dir = "app/smoke/"
			tagged, invalid := dir+tc.tagged, dir+tc.invalid
			repo := testgit.Init(t, map[string]string{
				".gitattributes": golangciAttributes,
				"app/go.mod":     golangciGoMod("example.com/app"),
			})
			base := testgit.Git(t, repo, "rev-parse", "HEAD")
			files := map[string]string{
				tagged:  "//go:build smoke\n\npackage smoke\n",
				invalid: "//go:build smoke &&\n\npackage smoke\n",
			}
			changed := []string{tagged, invalid}
			if tc.buildable != "" {
				buildable := dir + tc.buildable
				files[buildable] = "package smoke\n"
				changed = append(changed, buildable)
			}
			head := testgit.Commit(t, repo, files, nil, "add the smoke package")
			ageGolangciFixtureFiles(t, repo, changed...)
			env := golangciTestEnv(t, repo, base, head)
			side := run.Side{Name: "head", Root: repo, Files: changed}
			ctx := context.Background()
			plan, err := NewGolangci().Plan(ctx, env, nil, side.Files, false)
			if err != nil {
				t.Fatal(err)
			}
			calls, err := golangciCalls(ctx, env, side, plan.Units)
			if err != nil {
				t.Fatal(err)
			}
			calls, unread, err := golangciFilterCalls(ctx, repo, side.Files, calls)
			if err != nil {
				t.Fatal(err)
			}
			if want := []golangciCall{{Module: "app", Patterns: []string{"./smoke"}, GoWork: "off"}}; !reflect.DeepEqual(calls, want) {
				t.Errorf("golangci-lint calls = %+v, want %+v", calls, want)
			}
			if !reflect.DeepEqual(unread, []string{tagged}) {
				t.Errorf("unread = %v, want [%s]", unread, tagged)
			}
		})
	}
}

// ageGolangciFixtureFiles lets Go use the module index, which skips recently modified files.
func ageGolangciFixtureFiles(t *testing.T, repo string, files ...string) {
	t.Helper()
	stamp := time.Now().Add(-time.Minute)
	for _, file := range files {
		if err := os.Chtimes(filepath.Join(repo, filepath.FromSlash(file)), stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
}

// TestGolangciNamesATagOnlyPackagesFileUnreadInAWholeModuleCall: a change to a module's go.mod
// makes its call the whole module, ./..., and go's ./... leaves out a package whose Go files the
// default build tags all leave out, so golangci-lint never reads a changed file there. The side
// names that file unread, for a PARTIAL row, as it does when the call names the package.
func TestGolangciNamesATagOnlyPackagesFileUnreadInAWholeModuleCall(t *testing.T) {
	const tagged = "app/smoke/smoke.go"
	repo := testgit.Init(t, map[string]string{
		".gitattributes": golangciAttributes,
		"app/go.mod":     golangciGoMod("example.com/app"),
		tagged:           "//go:build smoke\n\npackage smoke\n",
		"app/p/p.go":     "package p\n",
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	head := testgit.Commit(t, repo, map[string]string{
		"app/go.mod": golangciGoMod("example.com/app") + "\n// The module's one comment.\n",
		tagged:       "//go:build smoke\n\npackage smoke\n\nconst smoke = true\n",
	}, nil, "edit the go.mod and the smoke package")
	ageGolangciFixtureFiles(t, repo, tagged, "app/p/p.go")
	env := golangciTestEnv(t, repo, base, head)
	side := run.Side{Name: "head", Root: repo, Files: []string{"app/go.mod", tagged}}
	ctx := context.Background()
	plan, err := NewGolangci().Plan(ctx, env, nil, side.Files, false)
	if err != nil {
		t.Fatal(err)
	}
	calls, err := golangciCalls(ctx, env, side, plan.Units)
	if err != nil {
		t.Fatal(err)
	}
	if want := []golangciCall{{Module: "app", Patterns: []string{"./..."}, GoWork: "off"}}; !reflect.DeepEqual(calls, want) {
		t.Fatalf("golangci-lint calls = %+v, want %+v", calls, want)
	}
	_, unread, err := golangciFilterCalls(ctx, repo, side.Files, calls)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(unread, []string{tagged}) {
		t.Fatalf("unread = %v, want [%s]: golangci-lint's ./... never reads it", unread, tagged)
	}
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

// TestGolangciReadGoList excludes only packages with Go's build-constraints error. Other
// errors may contain tabs and newlines without changing how the next package is read.
func TestGolangciReadGoList(t *testing.T) {
	out := `{"Dir":"/r/app/q","IgnoredGoFiles":["q_smoke_test.go"],"Error":{"Err":"build constraints exclude all Go files in /r/app/q"}}
{"Dir":"/r/app/smoke","IgnoredGoFiles":["a_test.go"],"Error":{"Err":"b_test.go: parsing //go:build line:\n\tunexpected end of expression"}}
{"Dir":"/r/app/p","IgnoredGoFiles":["p_e2e_test.go","p_windows.go"]}
{"Dir":"/r/app/r","Error":{"Err":"no Go files in /r/app/r"}}`
	ignored, excluded := map[string]bool{}, map[string]bool{}
	if err := golangciReadGoList([]byte(out), ignored, excluded); err != nil {
		t.Fatal(err)
	}
	wantIgnored := map[string]bool{
		"/r/app/p/p_e2e_test.go": true,
		"/r/app/p/p_windows.go":  true,
		"/r/app/smoke/a_test.go": true,
	}
	if !reflect.DeepEqual(ignored, wantIgnored) {
		t.Errorf("ignored = %v, want %v", ignored, wantIgnored)
	}
	if want := map[string]bool{"/r/app/q": true}; !reflect.DeepEqual(excluded, want) {
		t.Errorf("excluded = %v, want %v", excluded, want)
	}
}
