package tools

import (
	"context"
	"reflect"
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
	base := testgit.Init(t, map[string]string{"README.md": "# Empty base\n"})
	head := testgit.Init(t, map[string]string{
		"bun.lock":                 tscLockWith("5.9.3"),
		"packages/a/tsconfig.json": "{}\n",
	})
	env := run.Env{BaseRoot: base, HeadRoot: head, Temp: t.TempDir(), Cache: t.TempDir()}
	tool := NewTsc()
	plan, err := tool.Plan(context.Background(), env, nil, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", t.TempDir())
	res, err := tool.Run(context.Background(), env, run.Side{Name: "base", Root: base}, plan)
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
