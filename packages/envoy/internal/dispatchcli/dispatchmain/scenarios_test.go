package main

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/rogpeppe/go-internal/testscript"
	"github.com/sjawhar/envoy/clitest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/openapifiles/openapifilestest"
)

const repositoryRoot = "../../../../.."

var coreScenarioDirs = []string{
	filepath.Join("..", "corecmd", "testdata"),
	filepath.Join("..", "corecmd", "testdata", "script"),
}

func dispatchBinary(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "dispatch"})
}

func coreScenarioFiles(t *testing.T) []string {
	t.Helper()
	var files []string
	for _, dir := range coreScenarioDirs {
		found, err := filepath.Glob(filepath.Join(dir, "*.txtar"))
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, found...)
	}
	if len(files) == 0 {
		t.Fatalf("the core scenario directories %q hold no txtar file: UNKNOWN", coreScenarioDirs)
	}
	return files
}

// TestCoreScenarios runs each scenario file of the core leaves (the txtar files of corecmd's
// testdata and testdata/script) against the dispatch binary that main builds, with the commands
// dispatch-exit CODE ARGS... and exits CODE PROGRAM ARGS..., which fail on any other exit code.
// DISPATCH_TEST_PUBLIC_OPENAPI and DISPATCH_TEST_INTERNAL_OPENAPI name the committed public and
// internal OpenAPI documents, so route check holds the /api/v2 routes that the declarations send
// to the first and the /api/internal routes to the second.
func TestCoreScenarios(t *testing.T) {
	files := coreScenarioFiles(t)
	public, internal := committedOpenAPI(t)
	t.Logf("%d core scenario files: %q", len(files), files)
	clitest.Scripts(t, dispatchBinary(t), testscript.Params{
		Files: files,
		Setup: func(env *testscript.Env) error {
			env.Setenv("DISPATCH_TEST_PUBLIC_OPENAPI", public)
			env.Setenv("DISPATCH_TEST_INTERNAL_OPENAPI", internal)
			return nil
		},
		Cmds: map[string]func(*testscript.TestScript, bool, []string){"dispatch-exit": dispatchExit, "exits": exits},
	})
}

func committedOpenAPI(t *testing.T) (public, internal string) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, document string) string {
		data, err := openapifilestest.Read(filepath.Join(repositoryRoot, filepath.FromSlash(document)))
		if err != nil {
			t.Fatalf("read the committed OpenAPI document %s: %v", document, err)
		}
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	return write("public.json", "packages/contracts/schemas/dispatch-openapi-v2.json"),
		write("internal.json", "packages/contracts/schemas/dispatch-openapi-internal.json")
}

func dispatchExit(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 2 {
		ts.Fatalf("use dispatch-exit CODE ARGS...")
	}
	wantExit(ts, args[0], ts.Getenv("CLI_BINARY"), args[1:])
}

func exits(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 2 {
		ts.Fatalf("use exits CODE PROGRAM [ARGS...]")
	}
	wantExit(ts, args[0], args[1], args[2:])
}

func wantExit(ts *testscript.TestScript, code, program string, args []string) {
	want, err := strconv.Atoi(code)
	ts.Check(err)
	got := 0
	if err := ts.Exec(program, args...); err != nil {
		var exit *exec.ExitError
		if !errors.As(err, &exit) {
			ts.Fatalf("%s did not run: %v", program, err)
		}
		got = exit.ExitCode()
	}
	if got != want {
		ts.Fatalf("%s %q exited %d, want %d", filepath.Base(program), args, got, want)
	}
}

type migrationTable struct {
	Source string `json:"source"`
	Rows   []struct {
		Old   string   `json:"old"`
		Class string   `json:"class"`
		New   []string `json:"new"`
	} `json:"rows"`
}

func specMigration(t *testing.T) migrationTable {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "tree", "migration.json"))
	if err != nil {
		t.Fatal(err)
	}
	var table migrationTable
	if err := json.Unmarshal(data, &table); err != nil {
		t.Fatal(err)
	}
	if len(table.Rows) == 0 {
		t.Fatal("the migration table of testdata/tree holds no row: UNKNOWN")
	}
	return table
}

func coreManifest(t *testing.T) clitest.Manifest {
	t.Helper()
	manifest, err := clitest.ReadManifest(filepath.Join("testdata", "tree", "inventory.json"), filepath.Join("testdata", "tree", "branch.json"))
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Program != "dispatch" {
		t.Fatalf("the inventory names program %q, not dispatch", manifest.Program)
	}
	return manifest
}

func oldFormLeaves(t *testing.T) []string {
	t.Helper()
	set := map[string]bool{}
	for _, row := range specMigration(t).Rows {
		if row.Class != "retired" && row.Class != "split" {
			continue
		}
		for _, path := range row.New {
			set[path] = true
		}
	}
	if len(set) == 0 {
		t.Fatal("the migration table names no new path of a retired or split row: UNKNOWN")
	}
	return slices.Sorted(maps.Keys(set))
}

// TestCoreLeafLedger is c-scenarios on INFRA-3469-dispatch-core: each leaf of the branch's manifest
// is in help --json of the dispatch binary, its help makes no request, and the core scenario files
// hold a scenario of each kind that clitest.Leaves asks for it. The manifest is the inventory of
// testdata/tree less the leaves that branch.json leaves out. A leaf needs an old-forms scenario when
// it is the new path of a retired or split row of the migration table of testdata/tree.
func TestCoreLeafLedger(t *testing.T) {
	manifest := coreManifest(t)
	t.Logf("the manifest of %s holds %d leaves: %q", manifest.Branch, len(manifest.Leaves), manifest.Leaves)
	recorder := clitest.NewRecorder(t)
	clitest.Leaves(t, dispatchBinary(t), clitest.Case{
		Commands: manifest.Commands(), Env: []string{"DISPATCH_URL=" + recorder.URL()}, Server: recorder,
	}, manifest, clitest.LeafScenarios{Dirs: coreScenarioDirs, OldForms: oldFormLeaves(t)})
}

// TestInventoryHoldsEachNewPath: the path of each new form of the migration table is a leaf of the
// inventory, so the two fixtures agree.
func TestInventoryHoldsEachNewPath(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "tree", "inventory.json"))
	if err != nil {
		t.Fatal(err)
	}
	var inventory struct {
		Leaves []struct {
			Path string `json:"path"`
		} `json:"leaves"`
	}
	if err := json.Unmarshal(data, &inventory); err != nil {
		t.Fatal(err)
	}
	leaves := map[string]bool{}
	for _, leaf := range inventory.Leaves {
		leaves[leaf.Path] = true
	}
	checked := 0
	for _, row := range specMigration(t).Rows {
		for _, path := range row.New {
			if !leaves[path] {
				t.Errorf("row %q names the new path %q, which is no leaf of the inventory", row.Old, path)
			}
			checked++
		}
	}
	if checked == 0 {
		t.Fatal("the migration table names no new path: UNKNOWN")
	}
	if len(strings.TrimSpace(specMigration(t).Source)) == 0 {
		t.Error("the migration table names no source")
	}
}
