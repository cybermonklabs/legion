package tools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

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

// emptySide is a side whose tree holds nothing: the base of a report against the empty tree.
// PATH holds no program, so a run that tried to install or run a tool would fail.
func emptySide(t *testing.T) run.Side {
	t.Helper()
	t.Setenv("PATH", t.TempDir())
	return run.Side{Name: "base", Root: t.TempDir()}
}

func TestTscOnASideWithNoProgramInstallsNothing(t *testing.T) {
	side := emptySide(t)
	tool := &tsc{pin: "5.9.3"}
	res, err := tool.Run(context.Background(), run.Env{HeadRoot: t.TempDir(), Temp: t.TempDir(), Cache: t.TempDir()}, side, run.Plan{Units: []string{"packages/a/tsconfig.json"}, Whole: true})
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
		res, err := tool.Run(context.Background(), run.Env{HeadRoot: t.TempDir(), Temp: t.TempDir(), Cache: t.TempDir()}, side, run.Plan{Whole: true})
		if err != nil {
			t.Fatalf("%s on a side with no package.json: %v", tool.Name(), err)
		}
		if res.Inputs != 0 || res.Version != tool.Pin() || len(res.Findings) != 0 {
			t.Fatalf("%s = %+v, want 0 inputs at the pin and no finding", tool.Name(), res)
		}
	}
}

// TestGolangciRefusesAChangedFileTheDefaultTagsLeaveOut: golangci-lint loads packages with the
// default build tags, so a changed file whose constraint needs a tag is never linted; the side is
// unreadable and names it, rather than reading as clean.
func TestGolangciRefusesAChangedFileTheDefaultTagsLeaveOut(t *testing.T) {
	const tagged = "app/p/p_e2e_test.go"
	repo := testgit.Init(t, map[string]string{
		".gitattributes": golangciAttributes,
		"app/go.mod":     golangciGoMod("example.com/app"),
		"app/p/p.go":     "package p\n\n// Name is the package's name.\nfunc Name() string { return \"p\" }\n",
		tagged:           "//go:build e2e\n\npackage p\n\nimport \"testing\"\n\nfunc TestName(t *testing.T) {}\n",
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	head := testgit.Commit(t, repo, map[string]string{tagged: "//go:build e2e\n\npackage p\n\nimport \"testing\"\n\nfunc TestName(t *testing.T) { _ = Name() }\n"}, nil, "edit the e2e test")
	env := golangciTestEnv(t, repo, base, head)
	// A cache that is a file: a run that reached the install would fail there, not on the check.
	cacheFile := filepath.Join(t.TempDir(), "not-a-directory")
	if err := os.WriteFile(cacheFile, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	env.Cache = cacheFile
	tool := NewGolangci()
	plan, err := tool.Plan(context.Background(), env, nil, []string{tagged}, false)
	if err != nil {
		t.Fatal(err)
	}
	_, err = tool.Run(context.Background(), env, run.Side{Name: "head", Root: repo, Files: []string{tagged}}, plan)
	var unreadable *run.Unreadable
	if !errors.As(err, &unreadable) || !strings.Contains(unreadable.Reason, tagged) {
		t.Fatalf("Run = %v, want *run.Unreadable naming %s", err, tagged)
	}
}

func TestGolangciIgnoredReadsGoList(t *testing.T) {
	out := "/r/app/p\tp_e2e_test.go\tp_windows.go\n/r/app/q\n"
	got := golangciIgnored([]byte(out))
	want := map[string]bool{"/r/app/p/p_e2e_test.go": true, "/r/app/p/p_windows.go": true}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("golangciIgnored = %v, want %v", got, want)
	}
}
