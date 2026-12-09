package tables

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

const sharedPackagesFile = PackageDir + "/shared-packages.txt"

// dispatchRoot is the repository whose notes the tests read. go test -args
// -dispatch-root=<checkout> points them at another checkout.
var dispatchRoot = flag.String("dispatch-root", "../../../../..", "the repository whose architecture notes the tests read")

// repositoryRoot is -dispatch-root as the tests read it, a relative one from the checkout's own
// directory of this package (testcheckout): under Bazel the runfiles tree holds only the files the
// target declares, each a link, and the notes' reader refuses a link.
func repositoryRoot(t testing.TB) string {
	t.Helper()
	return testcheckout.In(t, *dispatchRoot)
}

func TestTheLintCoversEveryDispatchPackage(t *testing.T) {
	claimed := func(dir string, files map[string]string) map[string]string {
		files[ArchitectureDir+"/dispatch-zzmodule.md"] = noteText("dispatch-server", nil, EnvoyTree+"/"+dir)
		return lintFixture(files)
	}
	for _, tc := range []struct {
		name  string
		dir   string
		files map[string]string
		want  []string
	}{
		{"a vendored descendant", "zzv", map[string]string{
			EnvoyTree + "/zzv/ok/ok.go":              "package ok\n",
			EnvoyTree + "/zzv/vendor/zzlib/zzlib.go": "package zzlib\n",
		}, []string{EnvoyTree + "/zzv/ok"}},
		{"a claimed directory whose only source is in a nested module", "zznest", map[string]string{
			EnvoyTree + "/zznest/sub/go.mod": "module example.com/nested\n\ngo 1.26\n",
			EnvoyTree + "/zznest/sub/sub.go": "package sub\n",
		}, nil},
		{"an ignore line over a claimed directory's only package", "zzignore", map[string]string{
			EnvoyTree + "/go.mod":        "module example.com/fixture\n\ngo 1.26\n\nignore ./zzignore\n",
			EnvoyTree + "/zzignore/p.go": "package zzignore\n",
		}, nil},
	} {
		t.Run(tc.name+" is covered as go list loads it", func(t *testing.T) {
			pattern := "./" + tc.dir + "/..."
			root := writeTree(t, claimed(tc.dir, tc.files))
			t.Setenv("GOWORK", "off") // This temporary module is not a member of the repository workspace.
			listed := goListDirs(t, root, pattern)
			if !slices.Equal(listed, tc.want) {
				t.Fatalf("go list %s = %v, want %v", pattern, listed, tc.want)
			}
			if got := coveredDirs(t, root, pattern); !slices.Equal(got, listed) {
				t.Errorf("the coverage rule's packages under %s = %v, want go list's %v", pattern, got, listed)
			}
			if patterns := claimPatterns(t, root); slices.Contains(patterns, pattern) != (len(tc.want) > 0) {
				t.Errorf("ClaimPatterns() = %v, want %s only where go list loads a package", patterns, pattern)
			}
		})
	}
}

// lintFixture is a fixture repository with dispatch-server.md, packages/envoy/go.mod and a package
// under each of the lint's fixed roots, with files added.
func lintFixture(files map[string]string) map[string]string {
	fixture := map[string]string{
		ArchitectureDir + "/dispatch-server.md":    "---\ntitle: Dispatch server\n---\nDispatch.\n",
		EnvoyTree + "/go.mod":                      "module example.com/fixture\n\ngo 1.26\n",
		EnvoyTree + "/cmd/dispatch/main.go":        "package main\n",
		EnvoyTree + "/internal/dispatch/core/c.go": "package core\n",
	}
	for name, data := range files {
		fixture[name] = data
	}
	return fixture
}

func claimPatterns(t *testing.T, root string) []string {
	t.Helper()
	patterns, err := ClaimPatterns(root)
	if err != nil {
		t.Fatal(err)
	}
	return patterns
}

// coveredDirs gives the directories of the packages under pattern that the coverage rule credits:
// the packages that go's ... wildcard loads, by the walk and the claimed files.
func coveredDirs(t *testing.T, root, pattern string) []string {
	t.Helper()
	set, tree, err := readLintTree(root)
	if err != nil {
		t.Fatal(err)
	}
	pkgs, err := set.loadable(tree)
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, pkg := range pkgs {
		if rel, _ := EnvoyRel(pkg.Dir); covered(matchers([]string{pattern}), rel) {
			dirs = append(dirs, pkg.Dir)
		}
	}
	return dirs
}

// goListDirs gives the directories, from the repository's root, of the packages that go list
// loads for pattern in a fixture whose module is example.com/fixture.
func goListDirs(t *testing.T, root, pattern string) []string {
	t.Helper()
	pkgs, err := goList(t.Context(), filepath.Join(root, EnvoyTree), []string{"-f", "{{.ImportPath}}", pattern})
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, pkg := range pkgs {
		rel, ok := strings.CutPrefix(pkg, "example.com/fixture/")
		if !ok {
			t.Fatalf("go list %s gave %s, outside the fixture's module", pattern, pkg)
		}
		dirs = append(dirs, EnvoyTree+"/"+rel)
	}
	return dirs
}

func goList(ctx context.Context, dir string, args []string) ([]string, error) {
	cmd := exec.CommandContext(ctx, "go", append([]string{"list"}, args...)...)
	cmd.Dir = dir
	out, err := cmd.Output()
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) {
		return nil, fmt.Errorf("go list: %w: %s", err, exitErr.Stderr)
	}
	if err != nil {
		return nil, fmt.Errorf("go list: %w", err)
	}
	return strings.Fields(string(out)), nil
}

func TestEveryDispatchPackageBelongsToOneModule(t *testing.T) {
	t.Run("the GOOS/GOARCH pairs are go tool dist list's", func(t *testing.T) {
		out, err := exec.CommandContext(t.Context(), "go", "tool", "dist", "list").Output()
		if err != nil {
			t.Fatal(err)
		}
		if pairs := strings.Fields(string(out)); !maps.Equal(setOf(pairs...), distPairs) {
			t.Errorf("go tool dist list = %v, want distPairs %v", pairs, distPairs)
		}
	})
}

type inventoryLists struct {
	outside []string // Paths under packages/envoy, each held by a module or shared, and not both.
	shared  []string // The shared Go files of internal/cistore and internal/contracts, under packages/envoy.
}

// inventoryProblems reads the notes of repo with the reader, keeping every claim that does not
// conflict, and names every problem of the inventory, each once: each claim conflict with both of
// its notes; each package of the walk that no module holds; each package of a wire family that
// neither its own module nor dispatch-lib claims; each directory and Go file that the lint cannot
// read, test files among them; a shared-packages.txt that cannot be read, and each of its lines
// that has no tab and reason, an empty path or no reason, or a path that is listed more than once,
// does not exist or cannot be read; each outside path that is held and shared, or neither; and
// each Go file of internal/cistore and internal/contracts that is a module's file claim and in the
// shared list, or neither. It returns the set for its caller's OrderProblems.
func inventoryProblems(t *testing.T, repo fs.FS, lists inventoryLists) (*Set, []Problem) {
	t.Helper()
	model, err := readArchitectureNotes(repo)
	if err != nil {
		t.Fatal(err)
	}
	set := &Set{}
	var problems []Problem
	if err := set.setModules(repo, model); err != nil {
		joined, ok := err.(interface{ Unwrap() []error })
		if !ok {
			t.Fatal(err)
		}
		for _, err := range joined.Unwrap() {
			problems = append(problems, Problem{Message: err.Error()})
		}
	}
	pkgs, err := set.Packages()
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range pkgs {
		if set.PackageModule(pkg.Dir) == "" {
			problems = append(problems, Problem{pkg.Dir, pkg.Dir + " has no Dispatch module claim"})
		}
		// A package below the wire root is held only where dispatch-lib or the module of its
		// family's name claims the family's directory.
		if rest, ok := strings.CutPrefix(pkg.Dir, WireRoot+"/"); ok {
			family, _, _ := strings.Cut(rest, "/")
			root := WireRoot + "/" + family
			if !slices.ContainsFunc(set.claims, func(c claim) bool {
				return c.kind == directoryClaim && c.path == root && (c.module == family || c.module == "lib")
			}) {
				problems = append(problems, Problem{pkg.Dir, fmt.Sprintf("%s: neither dispatch-%s.md nor dispatch-lib.md claims the wire family %s", pkg.Dir, family, root)})
			}
		}
	}
	problems = append(problems, set.treeProblems(true)...)

	shared, sharedProblems := sharedPackages(repo)
	problems = append(problems, sharedProblems...)
	for _, rel := range lists.outside {
		name := EnvoyTree + "/" + rel
		switch module := set.PackageModule(name); {
		case module != "" && shared[name]:
			problems = append(problems, Problem{name, fmt.Sprintf("%s belongs to dispatch-%s and is listed as shared", name, module)})
		case module == "" && !shared[name]:
			problems = append(problems, Problem{name, name + " is neither held by a module nor listed in " + sharedPackagesFile})
		}
	}

	listed := map[string]bool{}
	for _, rel := range lists.shared {
		listed[EnvoyTree+"/"+rel] = true
	}
	for _, dir := range []string{EnvoyTree + "/internal/cistore", EnvoyTree + "/internal/contracts"} {
		entries, err := fs.ReadDir(repo, dir)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".go") {
				continue
			}
			file := path.Join(dir, entry.Name())
			switch module, err := set.ModuleOf(file); {
			case err != nil:
				problems = append(problems, Problem{file, err.Error()})
			case module != "" && listed[file]:
				problems = append(problems, Problem{file, fmt.Sprintf("%s is a file claim of the module %s and is in the test's list of shared files", file, module)})
			case module == "" && !listed[file]:
				problems = append(problems, Problem{file, file + " has no module's file claim and is not in the test's list of shared files"})
			}
		}
	}
	return set, problems
}

// sharedPackages reads packages/envoy/internal/dispatch/tables/shared-packages.txt (one
// "path\treason" per line) from repo and reports any unreadable file, malformed line, duplicate
// path, or path that does not exist in repo.
func sharedPackages(repo fs.FS) (map[string]bool, []Problem) {
	shared := map[string]bool{}
	data, err := fs.ReadFile(repo, sharedPackagesFile)
	if err != nil {
		return shared, []Problem{{sharedPackagesFile, fmt.Sprintf("%s: %v", sharedPackagesFile, err)}}
	}
	var problems []Problem
	lineNum := 0
	for raw := range strings.Lines(string(data)) {
		lineNum++
		line := strings.TrimSuffix(strings.TrimSuffix(raw, "\n"), "\r")
		at := fmt.Sprintf("%s:%d", sharedPackagesFile, lineNum)
		p, reason, ok := strings.Cut(line, "\t")
		if !ok {
			problems = append(problems, Problem{sharedPackagesFile, fmt.Sprintf("%s: %q has no tab and reason", at, line)})
			continue
		}
		if strings.TrimSpace(p) == "" {
			problems = append(problems, Problem{sharedPackagesFile, fmt.Sprintf("%s: empty path in %q", at, line)})
			continue
		}
		if strings.TrimSpace(reason) == "" {
			problems = append(problems, Problem{p, fmt.Sprintf("%s: %s has no reason", at, p)})
			continue
		}
		if shared[p] {
			problems = append(problems, Problem{p, fmt.Sprintf("%s: %s is listed more than once", at, p)})
			continue
		}
		if _, err := fs.Stat(repo, p); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				problems = append(problems, Problem{p, fmt.Sprintf("%s: %s does not exist", at, p)})
			} else {
				problems = append(problems, Problem{p, fmt.Sprintf("%s: %s: %v", at, p, err)})
			}
			continue
		}
		shared[p] = true
	}
	return shared, problems
}
