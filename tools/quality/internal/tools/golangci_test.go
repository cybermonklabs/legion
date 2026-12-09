package tools

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/tools/quality/internal/census"
	"github.com/sjawhar/legion/tools/quality/internal/diag"
	"github.com/sjawhar/legion/tools/quality/internal/gitx"
	"github.com/sjawhar/legion/tools/quality/internal/run"
	"github.com/sjawhar/legion/tools/quality/internal/testgit"
)

// golangciAttributes classes the Go files of a test repository as the root .gitattributes does.
const golangciAttributes = `*.go        quality-class=go
go.mod      quality-class=go-module
go.sum      quality-class=go-module
go.work     quality-class=go-module
go.work.sum quality-class=go-module
`

// golangciTestEnv is an Env over repo as the report builds one: each side's classes from Git's
// attributes, the base side's at the commit base and the head side's in the work tree.
func golangciTestEnv(t *testing.T, repo, base, head string) run.Env {
	t.Helper()
	return run.Env{
		Repo: repo, HeadRoot: repo, Base: base, Head: head,
		Temp: t.TempDir(), Cache: t.TempDir(),
		ConfigSource: configIn(repo),
		Classes: func(side string, paths []string) (map[string]string, error) {
			source := ""
			if side == "base" {
				source = base
			}
			return census.ClassifyAt(context.Background(), repo, source, paths)
		},
		Deadline: 6 * time.Minute,
	}
}

// golangciTestdata reads a captured output of testdata/golangci.
func golangciTestdata(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "golangci", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// golangciGoMod is a go.mod for the module path module.
func golangciGoMod(module string) string { return "module " + module + "\n\ngo 1.27.3\n" }

func TestGolangciParsesItsJSON(t *testing.T) {
	// testdata/golangci/errcheck.json.out is the file
	//   GOWORK=off golangci-lint run --config .golangci.yml --output.json.path errcheck.json.out --output.text.path stderr ./cmd/tidy
	// wrote, with golangci-lint v2.15.0 and this repository's .golangci.yml, in a module
	// example.com/capture whose cmd/tidy/main.go calls os.Remove("scratch.txt") and drops its
	// error. It exited 1.
	findings, err := golangciParse("packages/capture", 1, golangciTestdata(t, "errcheck.json.out"), nil)
	if err != nil {
		t.Fatal(err)
	}
	want := []diag.Finding{{
		Tool:    census.Golangci,
		Rule:    "errcheck",
		Path:    "packages/capture/cmd/tidy/main.go",
		Line:    6,
		Message: "Error return value of `os.Remove` is not checked",
	}}
	if !reflect.DeepEqual(findings, want) {
		t.Fatalf("findings = %#v\nwant %#v", findings, want)
	}
}

func TestGolangciTypecheckIsUnreadable(t *testing.T) {
	// testdata/golangci/typecheck.json.out is the file the command of TestGolangciParsesItsJSON
	// wrote over the same module with `var count int = "three"` in cmd/tidy/main.go: one finding
	// of the linter typecheck. It exited 1.
	_, err := golangciParse("packages/capture", 1, golangciTestdata(t, "typecheck.json.out"), nil)
	var unreadable *run.Unreadable
	if !errors.As(err, &unreadable) {
		t.Fatalf("err = %v, want *run.Unreadable", err)
	}
	for _, part := range []string{"packages/capture/cmd/tidy/main.go", `cannot use "three"`} {
		if !strings.Contains(unreadable.Reason, part) {
			t.Errorf("reason %q does not name %q", unreadable.Reason, part)
		}
	}
}

func TestGolangciExit3IsUnreadable(t *testing.T) {
	// testdata/golangci/unknown-flag.stderr is what the command of TestGolangciParsesItsJSON
	// printed on standard error with --no-such-flag added. It exited 3 and wrote no JSON.
	_, err := golangciParse("packages/capture", 3, nil, golangciTestdata(t, "unknown-flag.stderr"))
	var unreadable *run.Unreadable
	if !errors.As(err, &unreadable) {
		t.Fatalf("err = %v, want *run.Unreadable", err)
	}
	for _, part := range []string{"exited 3", "unknown flag: --no-such-flag"} {
		if !strings.Contains(unreadable.Reason, part) {
			t.Errorf("reason %q does not name %q", unreadable.Reason, part)
		}
	}
}

func TestGolangciJSONThatDoesNotParseIsUnreadable(t *testing.T) {
	for name, report := range map[string]string{"empty": "", "no Issues list": `{"Report":{}}`} {
		_, err := golangciParse("svc", 0, []byte(report), nil)
		var unreadable *run.Unreadable
		if !errors.As(err, &unreadable) {
			t.Errorf("%s: err = %v, want *run.Unreadable", name, err)
		}
	}
}

func TestGolangciFindingOutsideItsModuleIsUnreadable(t *testing.T) {
	for _, name := range []string{"../other/x.go", "/abs/x.go"} {
		report := `{"Issues":[{"FromLinter":"errcheck","Text":"t","Pos":{"Filename":"` + name + `","Line":1}}]}`
		_, err := golangciParse("svc", 1, []byte(report), nil)
		var unreadable *run.Unreadable
		if !errors.As(err, &unreadable) || !strings.Contains(unreadable.Reason, name) {
			t.Errorf("%s: err = %v, want *run.Unreadable naming it", name, err)
		}
	}
}

func TestGolangciPlanMapsFilesToPackagesAndModules(t *testing.T) {
	files := map[string]string{
		".gitattributes":            golangciAttributes,
		"svc/go.mod":                golangciGoMod("example.com/svc"),
		"svc/cmd/run/main.go":       "package main\n\nfunc main() {}\n",
		"svc/internal/store/a.go":   "package store\n",
		"svc/internal/store/b.go":   "package store\n",
		"svc/plugin/go.mod":         golangciGoMod("example.com/svc/plugin"),
		"svc/plugin/p.go":           "package plugin\n",
		"svc/internal/unchanged.go": "package internal\n",
	}
	repo := testgit.Init(t, files)
	rev := testgit.Git(t, repo, "rev-parse", "HEAD")
	env := golangciTestEnv(t, repo, rev, rev)
	changed := []string{"svc/cmd/run/main.go", "svc/internal/store/a.go", "svc/internal/store/b.go", "svc/plugin/p.go"}
	plan, err := NewGolangci().Plan(context.Background(), env, changed, changed, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"svc/cmd/run", "svc/internal/store", "svc/plugin"}; !reflect.DeepEqual(plan.Units, want) {
		t.Fatalf("units = %q, want %q", plan.Units, want)
	}
	calls, err := golangciCalls(context.Background(), env, run.Side{Name: "head", Root: repo, Files: changed}, plan.Units)
	if err != nil {
		t.Fatal(err)
	}
	want := []golangciCall{
		{Module: "svc", Patterns: []string{"./cmd/run", "./internal/store"}, GoWork: "off"},
		{Module: "svc/plugin", Patterns: []string{"."}, GoWork: "off"},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %+v\nwant %+v", calls, want)
	}
}

func TestGolangciGoModChangeSelectsTheWholeModule(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		".gitattributes": golangciAttributes,
		"go.work":        "go 1.27.3\n\nuse (\n\t.\n\t./lib\n)\n",
		"go.mod":         golangciGoMod("example.com/root"),
		"go.sum":         "",
		"main.go":        "package main\n\nfunc main() {}\n",
		"lib/go.mod":     golangciGoMod("example.com/lib"),
		"lib/x/x.go":     "package x\n",
	})
	rev := testgit.Git(t, repo, "rev-parse", "HEAD")
	env := golangciTestEnv(t, repo, rev, rev)
	gowork := filepath.Join(repo, "go.work")
	for _, c := range []struct {
		changed []string
		units   []string
		calls   []golangciCall
	}{
		// A go.sum reads as its module, here the root module ".".
		{[]string{"go.sum"}, []string{"./..."}, []golangciCall{{".", []string{"./..."}, gowork}}},
		// A changed package of a module whose go.mod changed is read with the whole module.
		{[]string{"lib/go.mod", "lib/x/x.go"}, []string{"lib/...", "lib/x"}, []golangciCall{{"lib", []string{"./..."}, gowork}}},
		// A go.work reads as every module it uses.
		{[]string{"go.work"}, []string{"./...", "lib/..."}, []golangciCall{{".", []string{"./..."}, gowork}, {"lib", []string{"./..."}, gowork}}},
	} {
		plan, err := NewGolangci().Plan(context.Background(), env, nil, c.changed, false)
		if err != nil {
			t.Fatalf("%q: %v", c.changed, err)
		}
		if !reflect.DeepEqual(plan.Units, c.units) {
			t.Errorf("%q: units = %q, want %q", c.changed, plan.Units, c.units)
			continue
		}
		calls, err := golangciCalls(context.Background(), env, run.Side{Name: "head", Root: repo, Files: c.changed}, plan.Units)
		if err != nil {
			t.Fatalf("%q: %v", c.changed, err)
		}
		if !reflect.DeepEqual(calls, c.calls) {
			t.Errorf("%q: calls = %+v\nwant %+v", c.changed, calls, c.calls)
		}
	}
}

func TestGolangciFileOutsideEveryModuleIsUnreadable(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		".gitattributes": golangciAttributes,
		"svc/go.mod":     golangciGoMod("example.com/svc"),
		"svc/a.go":       "package svc\n",
		"gen/gen.go":     "package main\n",
	})
	rev := testgit.Git(t, repo, "rev-parse", "HEAD")
	_, err := NewGolangci().Plan(context.Background(), golangciTestEnv(t, repo, rev, rev), nil, []string{"svc/a.go", "gen/gen.go"}, false)
	var unreadable *run.Unreadable
	if !errors.As(err, &unreadable) || !strings.Contains(unreadable.Reason, "gen/gen.go") {
		t.Fatalf("err = %v, want *run.Unreadable naming gen/gen.go", err)
	}
}

func TestGolangciNewModuleRunsHeadOnly(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		".gitattributes": golangciAttributes,
		"svc/go.mod":     golangciGoMod("example.com/svc"),
		"svc/a.go":       "package svc\n",
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	added := []string{"newmod/go.mod", "newmod/main.go"}
	head := testgit.Commit(t, repo, map[string]string{
		"newmod/go.mod":  golangciGoMod("example.com/newmod"),
		"newmod/main.go": "package main\n\nfunc main() {}\n",
	}, nil, "add a module")
	baseRoot := filepath.Join(t.TempDir(), "base")
	testgit.Git(t, repo, "worktree", "add", "--detach", baseRoot, base)
	env := golangciTestEnv(t, repo, base, head)
	env.BaseRoot = baseRoot
	plan, err := NewGolangci().Plan(context.Background(), env, nil, added, false)
	if err != nil {
		t.Fatal(err)
	}
	baseCalls, err := golangciCalls(context.Background(), env, run.Side{Name: "base", Root: baseRoot}, plan.Units)
	if err != nil {
		t.Fatal(err)
	}
	if len(baseCalls) != 0 {
		t.Errorf("base calls = %+v, want none: the base has no module newmod", baseCalls)
	}
	headCalls, err := golangciCalls(context.Background(), env, run.Side{Name: "head", Root: repo, Files: added}, plan.Units)
	if err != nil {
		t.Fatal(err)
	}
	if want := []golangciCall{{Module: "newmod", Patterns: []string{"./..."}, GoWork: "off"}}; !reflect.DeepEqual(headCalls, want) {
		t.Errorf("head calls = %+v, want %+v", headCalls, want)
	}
}

func TestGolangciDeletedPackageRunsBaseOnly(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		".gitattributes":            golangciAttributes,
		"svc/go.mod":                golangciGoMod("example.com/svc"),
		"svc/old/a.go":              "package old\n",
		"svc/old/testdata/keep.txt": "kept\n",
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	deleted := []string{"svc/old/a.go"}
	head := testgit.Commit(t, repo, nil, deleted, "delete the package")
	baseRoot := filepath.Join(t.TempDir(), "base")
	testgit.Git(t, repo, "worktree", "add", "--detach", baseRoot, base)
	env := golangciTestEnv(t, repo, base, head)
	env.BaseRoot = baseRoot
	plan, err := NewGolangci().Plan(context.Background(), env, deleted, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	baseCalls, err := golangciCalls(context.Background(), env, run.Side{Name: "base", Root: baseRoot, Files: deleted}, plan.Units)
	if err != nil {
		t.Fatal(err)
	}
	if want := []golangciCall{{Module: "svc", Patterns: []string{"./old"}, GoWork: "off"}}; !reflect.DeepEqual(baseCalls, want) {
		t.Errorf("base calls = %+v, want %+v", baseCalls, want)
	}
	// The directory stays on the head, with no Go file: golangci-lint would refuse it.
	headCalls, err := golangciCalls(context.Background(), env, run.Side{Name: "head", Root: repo}, plan.Units)
	if err != nil {
		t.Fatal(err)
	}
	if len(headCalls) != 0 {
		t.Errorf("head calls = %+v, want none: the head holds no Go file of svc/old", headCalls)
	}
}

func TestGolangciModuleOutsideGoWorkRunsWithGoworkOff(t *testing.T) {
	repo := testgit.Init(t, map[string]string{
		".gitattributes": golangciAttributes,
		"go.work":        "go 1.27.3\n\nuse ./listed\n",
		"listed/go.mod":  golangciGoMod("example.com/listed"),
		"listed/a.go":    "package listed\n",
		"outside/go.mod": golangciGoMod("example.com/outside"),
		"outside/b.go":   "package outside\n",
		"own/go.work":    "go 1.27.3\n\nuse .\n",
		"own/go.mod":     golangciGoMod("example.com/own"),
		"own/c.go":       "package own\n",
	})
	rev := testgit.Git(t, repo, "rev-parse", "HEAD")
	env := golangciTestEnv(t, repo, rev, rev)
	changed := []string{"listed/a.go", "outside/b.go", "own/c.go"}
	plan, err := NewGolangci().Plan(context.Background(), env, nil, changed, false)
	if err != nil {
		t.Fatal(err)
	}
	calls, err := golangciCalls(context.Background(), env, run.Side{Name: "head", Root: repo, Files: changed}, plan.Units)
	if err != nil {
		t.Fatal(err)
	}
	want := []golangciCall{
		{Module: "listed", Patterns: []string{"."}, GoWork: filepath.Join(repo, "go.work")},
		{Module: "outside", Patterns: []string{"."}, GoWork: "off"},
		{Module: "own", Patterns: []string{"."}, GoWork: filepath.Join(repo, "own", "go.work")},
	}
	if !reflect.DeepEqual(calls, want) {
		t.Fatalf("calls = %+v\nwant %+v", calls, want)
	}
}

const golangciTestGoVersion = "go1.27.3"

// stubGolangciGo puts a go on PATH that reports a toolchain and writes a stand-in binary.
func stubGolangciGo(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	stub := `#!/bin/sh
[ "$GOWORK" = off ] && [ -z "$GOFLAGS" ] && [ "$(cd "$GOBIN" && pwd -P)" = "$(pwd -P)" ] || exit 1
case "$*" in
	'env GOVERSION') printf '%s\n' '` + golangciTestGoVersion + `' ;;
	'install ` + golangciPackage + `@` + GolangciVersion + `') printf 'installed' > "$GOBIN/golangci-lint" ;;
	*) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "go"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
}

func TestGolangciInstallReusesTheBinary(t *testing.T) {
	cache := t.TempDir()
	bin := filepath.Join("golangci-lint-"+GolangciVersion+"-"+golangciTestGoVersion, "golangci-lint")
	testgit.Write(t, cache, map[string]string{bin: "cached"})
	stubGolangciGo(t)
	got, err := golangciInstall(context.Background(), run.Env{Cache: cache})
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(cache, bin); got != want {
		t.Fatalf("golangciInstall = %s, want %s", got, want)
	}
	data, err := os.ReadFile(got)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "cached" {
		t.Fatalf("binary contents = %q, want cached", data)
	}
}

func TestGolangciInstallIgnoresOtherGoVersions(t *testing.T) {
	stubGolangciGo(t)
	key := "golangci-lint-" + GolangciVersion
	for _, staleKey := range []string{key, key + "-go1.26.0"} {
		t.Run(staleKey, func(t *testing.T) {
			cache := t.TempDir()
			testgit.Write(t, cache, map[string]string{filepath.Join(staleKey, "golangci-lint"): "stale"})
			got, err := golangciInstall(context.Background(), run.Env{Cache: cache})
			if err != nil {
				t.Fatal(err)
			}
			want := filepath.Join(cache, key+"-"+golangciTestGoVersion, "golangci-lint")
			if got != want {
				t.Fatalf("golangciInstall = %s, want %s", got, want)
			}
			data, err := os.ReadFile(got)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != "installed" {
				t.Fatalf("binary contents = %q, want installed", data)
			}
		})
	}
}

// These are real subprocesses at the adapter's five cancellation boundaries. Successful
// preceding fixture commands only implement the protocols needed to reach the timed operation.
func TestGolangciDeadlineNamesEveryPhase(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	const child = `QUALITY_GOLANGCI_DEADLINE_CHILD=1 exec "$QUALITY_GOLANGCI_TEST_BINARY" -test.run=^TestGolangciDeadlineChild$`
	for _, phase := range []string{"golangciCalls", "golangciUnread", "golangciInstall", "golangciVersionOf", "golangciRunCall"} {
		t.Run(phase, func(t *testing.T) {
			files := map[string]string{
				".gitattributes": golangciAttributes,
				".golangci.yml":  "version: 2\n",
				"go.mod":         golangciGoMod("example.com/root"),
				"x.go":           "package root\n",
				"lib/go.mod":     golangciGoMod("example.com/lib"),
				"lib/y.go":       "package lib\n",
			}
			if phase == "golangciCalls" {
				files["go.work"] = "go 1.27.3\n\nuse (\n\t.\n\t./lib\n)\n"
			}
			repo := testgit.Init(t, files)
			rev := testgit.Git(t, repo, "rev-parse", "HEAD")
			env := golangciTestEnv(t, repo, rev, rev)
			env.BaseRoot = repo
			env.Deadline = time.Second
			programs := t.TempDir()
			goProgram := "#!/bin/sh\ncase \"$1\" in\n" +
				"work|install) " + child + " ;;\n" +
				"list)\n  if [ \"$QUALITY_GOLANGCI_PHASE\" = golangciUnread ] && [ \"${PWD##*/}\" = lib ]; then\n    " + child + "\n  fi\n  exit 0 ;;\n" +
				"esac\nexit 2\n"
			if err := testexec.WriteFile(filepath.Join(programs, "go"), []byte(goProgram), 0o755); err != nil {
				t.Fatal(err)
			}
			if phase == "golangciVersionOf" || phase == "golangciRunCall" {
				installed := filepath.Join(env.Cache, "golangci-lint-"+GolangciVersion, "golangci-lint")
				if err := os.MkdirAll(filepath.Dir(installed), 0o755); err != nil {
					t.Fatal(err)
				}
				program := "#!/bin/sh\ncase \"$1\" in\n" +
					"version)\n  if [ \"$QUALITY_GOLANGCI_PHASE\" = golangciVersionOf ]; then\n    " + child + "\n  fi\n  printf '%s\\n' '" + strings.TrimPrefix(GolangciVersion, "v") + "'\n  exit 0 ;;\n" +
					"run)\n  if [ \"${PWD##*/}\" = lib ]; then\n    " + child + "\n  fi\n" +
					"  while [ \"$#\" -gt 0 ]; do\n    if [ \"$1\" = --output.json.path ]; then\n      shift\n      printf '%s\\n' '{\"Issues\":[]}' > \"$1\"\n    fi\n    shift\n  done\n  exit 0 ;;\n" +
					"esac\nexit 2\n"
				if err := testexec.WriteFile(installed, []byte(program), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("PATH", programs+string(os.PathListSeparator)+os.Getenv("PATH"))
			t.Setenv("QUALITY_GOLANGCI_TEST_BINARY", bin)
			t.Setenv("QUALITY_GOLANGCI_PHASE", phase)
			row := run.Execute(context.Background(), NewGolangci(), env, []gitx.Change{{Status: 'M', Path: "x.go"}, {Status: 'M', Path: "lib/y.go"}})
			if row.Status != run.StatusFailed || !strings.HasPrefix(row.Reason, "base: did not end within 1s (") {
				t.Fatalf("row = %+v, want a failed side deadline", row)
			}
			for _, part := range []string{phase, "phase-child stdout", "phase-child stderr"} {
				if !strings.Contains(row.Reason, part) {
					t.Errorf("reason %q lost %q", row.Reason, part)
				}
			}
			if phase == "golangciUnread" || phase == "golangciRunCall" {
				root := repo
				if phase == "golangciUnread" {
					var err error
					root, err = filepath.EvalSymlinks(root)
					if err != nil {
						t.Fatal(err)
					}
				}
				want := phase + " 2/2 in " + filepath.Join(root, "lib")
				if !strings.Contains(row.Reason, want) {
					t.Errorf("reason %q lost call index and directory %q", row.Reason, want)
				}
			}
		})
	}
}

func TestGolangciDeadlineChild(t *testing.T) {
	if os.Getenv("QUALITY_GOLANGCI_DEADLINE_CHILD") != "1" {
		return
	}
	if _, err := fmt.Fprintln(os.Stdout, "phase-child stdout"); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintln(os.Stderr, "phase-child stderr"); err != nil {
		t.Fatal(err)
	}
	timer := time.NewTimer(time.Minute)
	defer timer.Stop()
	<-timer.C
}

func TestIntegrationGolangci(t *testing.T) {
	requireTools(t, "go", "git")
	config, err := os.ReadFile(filepath.Join("..", "..", "..", "..", ".golangci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	// app is a module of the workspace go.work, and tool a module outside it: golangci-lint reads
	// app with GOWORK set to go.work and tool with GOWORK=off, without which it exits 7.
	const program = "app/cmd/tidy/main.go"
	const library = "tool/tool.go"
	repo := testgit.Init(t, map[string]string{
		".gitattributes": golangciAttributes,
		".golangci.yml":  string(config),
		"go.work":        "go 1.27.3\n\nuse ./app\n",
		"app/go.mod":     golangciGoMod("example.com/app"),
		program:          "package main\n\nimport (\n\t\"fmt\"\n\t\"os\"\n)\n\nfunc main() {\n\tif err := os.Remove(\"scratch.txt\"); err != nil {\n\t\tfmt.Println(err)\n\t}\n}\n",
		"tool/go.mod":    golangciGoMod("example.com/tool"),
		library:          "package tool\n\n// Name is the tool's name.\nfunc Name() string { return \"tool\" }\n",
	})
	base := testgit.Git(t, repo, "rev-parse", "HEAD")
	head := testgit.Commit(t, repo, map[string]string{
		program: "package main\n\nimport \"os\"\n\nfunc main() {\n\tos.Remove(\"scratch.txt\")\n}\n",
		library: "package tool\n\n// Name is the tool's name.\nfunc Name() string { return \"tool\" }\n\n// Version is the tool's version.\nfunc Version() string { return \"1\" }\n",
	}, nil, "drop the error")
	baseRoot := filepath.Join(t.TempDir(), "base")
	testgit.Git(t, repo, "worktree", "add", "--detach", baseRoot, base)
	env := golangciTestEnv(t, repo, base, head)
	env.BaseRoot = baseRoot
	env.ConfigSource = configIn(baseRoot)
	if cache := os.Getenv("QUALITY_CACHE"); cache != "" {
		env.Cache = cache
	}
	tool := NewGolangci()
	ctx := context.Background()
	changed := []string{program, library}
	plan, err := tool.Plan(ctx, env, changed, changed, false)
	if err != nil {
		t.Fatal(err)
	}
	results := map[string]run.Result{}
	for name, root := range map[string]string{"base": baseRoot, "head": repo} {
		result, err := tool.Run(ctx, env, run.Side{Name: name, Root: root, Files: changed}, plan)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if result.Version != plan.Pin || result.Inputs != 2 {
			t.Fatalf("%s: version %q, inputs %d; want %q, 2", name, result.Version, result.Inputs, plan.Pin)
		}
		results[name] = result
	}
	if len(results["base"].Findings) != 0 {
		t.Errorf("base findings = %+v, want none", results["base"].Findings)
	}
	want := []diag.Finding{{
		Tool:    census.Golangci,
		Rule:    "errcheck",
		Path:    program,
		Line:    6,
		Message: "Error return value of `os.Remove` is not checked",
	}}
	if !reflect.DeepEqual(results["head"].Findings, want) {
		t.Errorf("head findings = %+v\nwant %+v", results["head"].Findings, want)
	}
}
