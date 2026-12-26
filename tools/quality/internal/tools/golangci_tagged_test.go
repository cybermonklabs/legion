package tools

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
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

const taggedFixtureAttrs = ".gitattributes quality-class=config\n*.go quality-class=go\ngo.mod quality-class=go-module\n"

func taggedFixtureEnv(t *testing.T, repo, base string) run.Env {
	t.Helper()
	temp := t.TempDir()
	env, err := run.NewEnv(context.Background(), repo, base, "HEAD", temp, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	env.BaseRoot = filepath.Join(temp, "base")
	testgit.Git(t, repo, "worktree", "add", "--detach", env.BaseRoot, base)
	return env
}

func TestGolangciTaggedPlanFreezesBothSidesWithoutUnrelatedModules(t *testing.T) {
	t.Parallel()
	for _, deletion := range []bool{false, true} {
		for _, shared := range []bool{false, true} {
			t.Run(fmt.Sprintf("deleted=%v/shared=%v", deletion, shared), func(t *testing.T) {
				t.Parallel()
				files := map[string]string{
					".gitattributes": taggedFixtureAttrs + "other/go.mod quality-class=go-module\n",
					"go.mod":         "module fixture\n\ngo 1.27\n",
					"other/go.mod":   "module other\n\ngo 1.27\n",
					"other/plain.go": "package other\n",
				}
				if shared {
					files["pkg/plain.go"] = "package pkg\n"
				}
				const tagged = "pkg/tagged_test.go"
				if deletion {
					files[tagged] = "//go:build twobuild\n\npackage pkg\n"
				}
				repo := testgit.Init(t, files)
				base := testgit.Git(t, repo, "rev-parse", "HEAD")
				changed := map[string]string{"other/plain.go": "package other\nvar Value = 1\n"}
				var removed []string
				if deletion {
					removed = []string{tagged}
				} else {
					changed[tagged] = "//go:build twobuild\n\npackage pkg\n"
				}
				testgit.Commit(t, repo, changed, removed, "change")
				env := taggedFixtureEnv(t, repo, base)
				env.GoBuildTags = []string{"twobuild"}
				var left, right []string
				if deletion {
					left = []string{tagged, "other/plain.go"}
					right = []string{"other/plain.go"}
				} else {
					left = []string{"other/plain.go"}
					right = []string{tagged, "other/plain.go"}
				}
				plan, err := NewGolangci().Plan(t.Context(), env, left, right, false)
				if err != nil {
					t.Fatal(err)
				}
				env.GoBuildTags[0] = "other"
				want := []run.GoVariant{{Tags: []string{"twobuild"}, Units: []string{"pkg"}}}
				if !reflect.DeepEqual(plan.GoVariants, want) {
					t.Fatalf("variants %+v, want %+v", plan.GoVariants, want)
				}
				for _, side := range []run.Side{{Name: "base", Root: env.BaseRoot}, {Name: "head", Root: repo}} {
					calls, err := golangciCalls(t.Context(), env, side, plan.GoVariants[0].Units)
					missing := !shared && ((side.Name == "base") != deletion)
					if missing {
						if err != nil || len(calls) != 0 {
							t.Fatalf("%s calls %+v (%v), want no call for the absent package", side.Name, calls, err)
						}
					} else if err != nil || len(calls) != 1 || !slices.Equal(calls[0].Patterns, []string{"./pkg"}) {
						t.Fatalf("%s calls %+v (%v), want ./pkg", side.Name, calls, err)
					}
				}
			})
		}
	}
}

func taggedFixture(t *testing.T) (run.Env, []gitx.Change) {
	t.Helper()
	files := map[string]string{
		".gitattributes":     taggedFixtureAttrs,
		".golangci.yml":      "version: \"2\"\n",
		"go.mod":             "module fixture\n\ngo 1.27\n",
		"pkg/plain.go":       "package pkg\nvar Plain = 1\nvar Second = 2\n",
		"pkg/default.go":     "//go:build !twobuild\n\npackage pkg\nvar Default = 1\n",
		"pkg/tagged_test.go": "//go:build twobuild\n\npackage pkg\nvar Tagged = 1\n",
		"pkg/other_test.go":  "//go:build othertag\n\npackage pkg\nvar Other = 1\n",
	}
	files[golangciModuleDir+"/go.mod"] = "module pinned\n"
	repo := testgit.Init(t, files)
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	testgit.Commit(t, repo, map[string]string{
		"pkg/plain.go":       "package pkg\nvar Plain = 3\nvar Second = 4\n",
		"pkg/default.go":     "//go:build !twobuild\n\npackage pkg\nvar Default = 3\n",
		"pkg/tagged_test.go": "//go:build twobuild\n\npackage pkg\nvar Tagged = 3\n",
		"pkg/other_test.go":  "//go:build othertag\n\npackage pkg\nvar Other = 3\n",
	}, nil, "change")
	env := taggedFixtureEnv(t, repo, base)
	bin := t.TempDir()
	goScript := `#!/bin/sh
[ -z "$GOFLAGS" ] || exit 91
case "$1 $2" in
  'env GOVERSION') echo go1.fixture; exit;;
esac
[ "$1" = list ] || exit 92
tag=default
for arg; do
  case "$arg" in -tags=*) tag=${arg#-tags=};; esac
done
[ ! -f ".fail-inventory-$tag" ] || { echo inventory-failure >&2; exit 2; }
cat ".fixture-$tag.inventory"
`
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(goScript), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GOFLAGS", "-tags=othertag")
	lint := `#!/bin/sh
[ "$1" != version ] || { echo 2.15.0; exit; }
[ -z "$GOFLAGS" ] || exit 91
tag=default
out=
while [ "$#" -gt 0 ]; do
  case "$1" in
    --build-tags) tag=$2; shift;;
    --output.json.path) out=$2; shift;;
  esac
  shift
done
[ ! -f ".fail-lint-$tag" ] || { echo lint-failure >&2; exit 2; }
cat ".fixture-$tag.lint" > "$out"
exit 1
`
	if err := os.MkdirAll(env.Cache, 0o755); err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256([]byte("module pinned\n"))
	cache := filepath.Join(env.Cache, fmt.Sprintf("golangci-lint-%s-go1.fixture-%x", GolangciVersion, digest[:6]))
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "golangci-lint"), []byte(lint), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{env.BaseRoot, env.HeadRoot} {
		for _, tag := range []string{"default", "twobuild"} {
			listed := golangciListed{Dir: filepath.Join(root, "pkg"), ImportPath: "fixture/pkg", Match: []string{"./pkg"}, GoFiles: []string{"plain.go"}}
			if tag == "default" {
				listed.GoFiles = append(listed.GoFiles, "default.go")
				listed.IgnoredGoFiles = []string{"tagged_test.go", "other_test.go"}
			} else {
				listed.TestGoFiles = []string{"tagged_test.go"}
				listed.IgnoredGoFiles = []string{"default.go", "other_test.go"}
			}
			data, err := json.Marshal(listed)
			if err != nil {
				t.Fatal(err)
			}
			testgit.Write(t, root, map[string]string{".fixture-" + tag + ".inventory": string(data)})
			issues := []map[string]any{
				{"FromLinter": "fixture", "Text": "overlap", "Pos": map[string]any{"Filename": "pkg/plain.go", "Line": 2, "Column": 1}},
				{"FromLinter": "fixture", "Text": "overlap", "Pos": map[string]any{"Filename": "pkg/plain.go", "Line": 3, "Column": 1}},
			}
			file := "pkg/default.go"
			if tag == "twobuild" {
				file = "pkg/tagged_test.go"
			}
			issues = append(issues, map[string]any{"FromLinter": "fixture", "Text": tag, "Pos": map[string]any{"Filename": file, "Line": 4, "Column": 1}})
			data, err = json.Marshal(map[string]any{"Issues": issues})
			if err != nil {
				t.Fatal(err)
			}
			testgit.Write(t, root, map[string]string{".fixture-" + tag + ".lint": string(data)})
		}
	}
	changes, err := gitx.Changes(context.Background(), repo, env.Base, env.Head)
	if err != nil {
		t.Fatal(err)
	}
	return env, changes
}

//nolint:paralleltest // The fixture changes PATH and GOFLAGS for its subprocesses.
func TestGolangciTaggedCoverageKeepsDefaultFindingsAndResidualUnread(t *testing.T) {
	env, changes := taggedFixture(t)
	plain := run.Execute(context.Background(), NewGolangci(), env, changes)
	if plain.Status != run.StatusPartial || len(plain.Delta.New) != 3 || len(plain.Coverage) != 0 {
		t.Fatalf("default row %+v, want PARTIAL with three findings and no variant evidence", plain)
	}
	env.GoBuildTags = []string{"twobuild"}
	row := run.Execute(context.Background(), NewGolangci(), env, changes)
	if row.Status != run.StatusPartial || !slices.Equal(row.Unread, []string{"pkg/other_test.go"}) {
		t.Fatalf("row %+v, want only othertag unread", row)
	}
	if len(row.Delta.New) != 4 || len(row.Delta.Fixed) != 4 || len(row.Delta.Unchanged) != 0 {
		t.Fatalf("delta %+v, want four distinct findings per side", row.Delta)
	}
	for _, file := range []string{"pkg/plain.go", "pkg/default.go", "pkg/tagged_test.go"} {
		if !slices.ContainsFunc(row.Delta.New, func(f diag.Finding) bool { return f.Path == file && f.Anchor != "" }) {
			t.Errorf("no anchored new finding for %s: %+v", file, row.Delta.New)
		}
	}
	if len(row.Coverage) != 4 {
		t.Fatalf("coverage %+v, want default and tagged on each side", row.Coverage)
	}
	for _, pass := range row.Coverage {
		if !pass.Complete || !slices.Equal(pass.Packages, []string{"pkg"}) || slices.Contains(pass.Covered, "pkg/other_test.go") {
			t.Errorf("invalid coverage %+v", pass)
		}
		if slices.Equal(pass.Tags, []string{"twobuild"}) && !slices.Contains(pass.Covered, "pkg/tagged_test.go") {
			t.Errorf("tagged pass did not cover tagged input: %+v", pass)
		}
	}
}

//nolint:paralleltest // The fixture changes PATH and GOFLAGS for its subprocesses.
func TestGolangciTaggedVariantFailureCannotBecomePartialOrClean(t *testing.T) {
	for _, phase := range []string{"inventory", "lint"} {
		t.Run(phase, func(t *testing.T) {
			env, changes := taggedFixture(t)
			env.GoBuildTags = []string{"twobuild"}
			testgit.Write(t, env.HeadRoot, map[string]string{".fail-" + phase + "-twobuild": "fail\n"})
			row := run.Execute(context.Background(), NewGolangci(), env, changes)
			if row.Status != run.StatusFailed || !strings.Contains(row.Reason, phase+"-failure") || !strings.Contains(row.Reason, "twobuild") {
				t.Fatalf("row %+v, want FAILED naming tagged %s failure", row, phase)
			}
			for _, pass := range row.Coverage {
				if pass.Side == "head" && len(pass.Tags) > 0 && (pass.Complete || len(pass.Covered) > 0) {
					t.Errorf("failed pass claims coverage: %+v", pass)
				}
			}
		})
	}
}

func TestGolangciVariantFindingsKeepMaximumOccurrenceMultiplicity(t *testing.T) {
	t.Parallel()
	a := golangciFinding{Finding: diag.Finding{Tool: census.Golangci, Rule: "r", Path: "a.go", Line: 2, Message: "same"}, Column: 1}
	b, c := a, a
	b.Line = 3
	c.Column = 5
	got := golangciMerge(nil, []golangciFinding{a, a, b})
	got = golangciMerge(got, []golangciFinding{a, b, c, c, c})
	want := []golangciFinding{a, a, b, c, c, c}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("merged %+v, want %+v", got, want)
	}
}

//nolint:paralleltest // The fixture changes PATH and GOFLAGS for its subprocesses.
func TestGolangciTaggedCoverageIsIndependentPerSide(t *testing.T) {
	env, changes := taggedFixture(t)
	env.GoBuildTags = []string{"twobuild"}
	listed := golangciListed{
		Dir: filepath.Join(env.BaseRoot, "pkg"), ImportPath: "fixture/pkg", Match: []string{"./pkg"},
		GoFiles: []string{"plain.go"}, IgnoredGoFiles: []string{"default.go", "tagged_test.go", "other_test.go"},
	}
	data, err := json.Marshal(listed)
	if err != nil {
		t.Fatal(err)
	}
	testgit.Write(t, env.BaseRoot, map[string]string{".fixture-twobuild.inventory": string(data)})
	row := run.Execute(context.Background(), NewGolangci(), env, changes)
	if row.Status != run.StatusPartial || !slices.Equal(row.Unread, []string{"pkg/other_test.go", "pkg/tagged_test.go"}) {
		t.Fatalf("row %+v, want the base's unread tagged file retained", row)
	}
}

//nolint:paralleltest // The fixture changes PATH and GOFLAGS for its subprocesses.
func TestGolangciTaggedCoverageCompletesWhenEveryChangedTagIsRead(t *testing.T) {
	env, changes := taggedFixture(t)
	env.GoBuildTags = []string{"twobuild"}
	changes = slices.DeleteFunc(changes, func(change gitx.Change) bool { return change.Path == "pkg/other_test.go" })
	row := run.Execute(t.Context(), NewGolangci(), env, changes)
	if row.Status != run.StatusRan || len(row.Unread) != 0 || len(row.Delta.New) != 4 || len(row.Delta.Fixed) != 4 {
		t.Fatalf("row %+v, want complete coverage with all four findings per side", row)
	}
}

//nolint:paralleltest // The fixture changes PATH and GOFLAGS for its subprocesses.
func TestGolangciTaggedMalformedAndTypecheckReportsFail(t *testing.T) {
	for _, output := range []struct {
		name, report, reason string
	}{
		{"parse", "{", "does not parse"},
		{"missing issues", "{}", "no Issues list"},
		{"typecheck", `{"Issues":[{"FromLinter":"typecheck","Text":"undefined: missing","Pos":{"Filename":"pkg/tagged_test.go","Line":4}}]}`, "could not type-check"},
	} {
		t.Run(output.name, func(t *testing.T) {
			env, changes := taggedFixture(t)
			env.GoBuildTags = []string{"twobuild"}
			testgit.Write(t, env.HeadRoot, map[string]string{".fixture-twobuild.lint": output.report})
			row := run.Execute(t.Context(), NewGolangci(), env, changes)
			if row.Status != run.StatusFailed || !strings.Contains(row.Reason, output.reason) || !strings.Contains(row.Reason, "twobuild") {
				t.Fatalf("row %+v, want tagged %s failure", row, output.name)
			}
		})
	}
}

//nolint:paralleltest // The fixture changes PATH and GOFLAGS for its subprocesses.
func TestGolangciTaggedInventoryLoadAndJSONFailuresFail(t *testing.T) {
	for _, output := range []struct {
		name, report, reason string
	}{
		{"parse", "{", "does not parse"},
		{"load", `{"Dir":"/fixture/pkg","ImportPath":"fixture/pkg","Match":["./pkg"],"Error":{"Err":"cannot load tagged input"}}`, "cannot load tagged input"},
		{"dependency", `{"Dir":"/fixture/pkg","ImportPath":"fixture/pkg","Match":["./pkg"],"DepsErrors":[{"Err":"missing tagged dependency"}]}`, "missing tagged dependency"},
	} {
		t.Run(output.name, func(t *testing.T) {
			env, changes := taggedFixture(t)
			env.GoBuildTags = []string{"twobuild"}
			testgit.Write(t, env.HeadRoot, map[string]string{".fixture-twobuild.inventory": output.report})
			row := run.Execute(t.Context(), NewGolangci(), env, changes)
			if row.Status != run.StatusFailed || !strings.Contains(row.Reason, output.reason) || !strings.Contains(row.Reason, "twobuild") {
				t.Fatalf("row %+v, want tagged inventory %s failure", row, output.name)
			}
		})
	}
}
