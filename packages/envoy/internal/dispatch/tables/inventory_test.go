package tables

//ci:reads .dispatch/architecture/** The inventory tests read the architecture notes to resolve module claims.
//ci:reads packages/envoy/internal/dispatch/tables/lint-packages.txt TestTheLintCoversEveryDispatchPackage compares the lint input with the notes.
//ci:reads packages/envoy/internal/dispatch/tables/shared-packages.txt TestEveryDispatchPackageBelongsToOneModule reads the shared-package list.

import (
	"errors"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const inventoryRepo = "../../../../.."

func TestTheLintCoversEveryDispatchPackage(t *testing.T) {
	t.Run("repository", func(t *testing.T) {
		patterns, err := LintPackages(t.Context(), inventoryRepo)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile("lint-packages.txt")
		if err != nil {
			t.Fatal(err)
		}
		if want := strings.Join(patterns, "\n") + "\n"; string(data) != want {
			t.Errorf("lint-packages.txt is stale; from packages/envoy run go run ./internal/dispatch/tables/cmd/tables -lint-packages\ngot:\n%swant:\n%s", data, want)
		}
		listPackages(t, filepath.Join(inventoryRepo, envoyTree), strings.Fields(string(data))...)
	})

	t.Run("mixed note", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.CopyFS(repo, os.DirFS("testdata/lint-packages")); err != nil {
			t.Fatal(err)
		}
		t.Setenv("GOWORK", "off") // This temporary module is not a member of the repository workspace.
		patterns, err := LintPackages(t.Context(), repo)
		if err != nil {
			t.Fatal(err)
		}
		if want := "./internal/dispatch/api/..."; len(patterns) != 1 || patterns[0] != want {
			t.Fatalf("patterns for mixed note = %v, want [%s]", patterns, want)
		}
		listPackages(t, filepath.Join(repo, envoyTree), patterns...)
	})
}

func TestEveryDispatchPackageBelongsToOneModule(t *testing.T) {
	repo := os.DirFS(inventoryRepo)
	model, err := readArchitectureNotes(repo)
	if err != nil {
		t.Fatal(err)
	}
	var modules Set
	if err := modules.setModules(repo, model); err != nil {
		t.Fatal(err)
	}
	patterns := []string{
		"./internal/dispatch/...", "./cmd/dispatch...", "./dispatchblocks", "./dispatchbody",
		"./steprecord", "./going/...", "./loadtest/...", "./internal/tests3",
	}
	if _, err := fs.Stat(repo, envoyTree+"/dispatchwire"); err == nil {
		patterns = append(patterns, "./dispatchwire/...")
	} else if !errors.Is(err, fs.ErrNotExist) {
		t.Fatal(err)
	}
	for _, pkg := range listPackages(t, filepath.Join(inventoryRepo, envoyTree), patterns...) {
		rel, ok := strings.CutPrefix(pkg, "github.com/sjawhar/envoy/")
		if !ok {
			t.Errorf("go list returned a package outside Envoy: %s", pkg)
			continue
		}
		checkModule(t, &modules, envoyTree+"/"+rel, false)
		// The lib module's wire root does not reserve unclaimed families.
		if wire, ok := strings.CutPrefix(rel, "dispatchwire/"); ok {
			family, _, _ := strings.Cut(wire, "/")
			root := envoyTree + "/dispatchwire/" + family
			if family != "events" && !slices.ContainsFunc(modules.claims, func(c claim) bool {
				return c.path == root && c.module == family && c.kind == directoryClaim
			}) {
				t.Errorf("%s has no claim for its wire family in dispatch-%s.md", pkg, family)
			}
		}
	}

	shared := map[string]bool{}
	data, err := os.ReadFile("shared-packages.txt")
	if err != nil {
		t.Fatal(err)
	}
	lineNumber := 0
	for line := range strings.Lines(string(data)) {
		lineNumber++
		name, reason, ok := strings.Cut(strings.TrimRight(line, "\r\n"), "\t")
		if !ok || name == "" || reason == "" || strings.Contains(reason, "\t") {
			t.Fatalf("shared-packages.txt:%d: expected a non-empty path and reason separated by one tab", lineNumber)
		}
		if shared[name] {
			t.Fatalf("shared-packages.txt:%d: duplicate path %q", lineNumber, name)
		}
		shared[name] = true
	}

	// These are the 19 paths outside internal/dispatch from F-dispatch-server-233.
	for _, rel := range []string{
		"going", "dispatchblocks", "dispatchbody", "steprecord",
		"cmd/dispatch-seed", "cmd/dispatch-route-adopt", "cmd/spec-check", "cmd/architecture-check",
		"internal/runnerlog", "loadtest", "loadtest/browsertype", "loadtest/listenerclient",
		"loadtest/cluster", "loadtest/vm", "internal/weborigin", "internal/principal", "internal/pglisten",
		"internal/tests3", "internal/explaintest",
	} {
		name := envoyTree + "/" + rel
		checkModule(t, &modules, name, shared[name])
	}

	for _, rel := range []string{"internal/cistore", "internal/contracts"} {
		dir := envoyTree + "/" + rel
		files, err := fs.ReadDir(repo, dir)
		if err != nil {
			t.Fatal(err)
		}
		var claims []claim
		for _, note := range model.Components {
			for _, name := range note.Paths {
				// A claim of all Envoy does not say which note owns the shared files in this package.
				if name == dir || strings.HasPrefix(name, dir+"/") {
					c, err := readClaim(repo, name, note.ID)
					if err != nil {
						t.Fatal(err)
					}
					claims = append(claims, c)
				}
			}
		}
		for _, file := range files {
			if file.IsDir() || !strings.HasSuffix(file.Name(), ".go") || strings.HasSuffix(file.Name(), "_test.go") {
				continue
			}
			name := path.Join(dir, file.Name())
			if _, err := modules.ModuleOf(name); err != nil {
				t.Error(err)
			}
			claimed := false
			for _, c := range claims {
				if c.matches(name) {
					claimed = true
					break
				}
			}
			if !claimed {
				t.Errorf("%s has no claim in an architecture note", name)
			}
		}
	}
}

func checkModule(t *testing.T, modules *Set, name string, shared bool) {
	t.Helper()
	module, err := modules.ModuleOf(name)
	switch {
	case err != nil:
		t.Error(err)
	case module != "" && shared:
		t.Errorf("%s belongs to dispatch-%s and is listed as shared", name, module)
	case module == "" && !shared:
		t.Errorf("%s has no Dispatch module claim", name)
	}
}

func listPackages(t *testing.T, dir string, patterns ...string) []string {
	t.Helper()
	pkgs, err := goList(t.Context(), dir, append([]string{"-f", "{{.ImportPath}}"}, patterns...))
	if err != nil {
		t.Fatal(err)
	}
	return pkgs
}
