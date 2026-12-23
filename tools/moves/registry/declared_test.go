package registry_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/check"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/sealedbazel"
	"github.com/sjawhar/legion/tools/moves/internal/tsbridge"
)

type comparison struct {
	Base     string
	Head     string
	Main     string
	BaseIDs  []byte `json:"base_ids"`
	HeadIDs  []byte `json:"head_ids"`
	MainIDs  []byte `json:"main_ids"`
	Changed  []byte
	BaseTree string `json:"base_tree"`
	HeadTree string `json:"head_tree"`
	Logs     map[string][]byte
}

type declaredComparison struct {
	State, Mode  string
	ObjectFormat string `json:"object_format"`
	Entries      []comparison
}

func splitPaths(raw []byte) []string {
	if len(raw) == 0 {
		return nil
	}
	return strings.Split(string(raw), "\x00")
}

func runfile(t *testing.T, variable string) string {
	t.Helper()
	path := os.Getenv(variable)
	if path == "" {
		t.Fatalf("Bazel did not declare %s", variable)
	}
	return filepath.Join(os.Getenv("TEST_SRCDIR"), path)
}

func readDeclared(t *testing.T, path string) declaredComparison {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var data declaredComparison
	if err := json.Unmarshal(raw, &data); err != nil {
		t.Fatal(err)
	}
	return data
}

// The two targets of this package, each of which names itself in registryTargetEnv.
const (
	registryTargetEnv    = "LEGION_REGISTRY_TARGET"
	registryTestTarget   = "//tools/moves/registry:registry_test"
	registryNativeTarget = "//tools/moves/registry:registry_native_test"
)

// registryTargetOf is the one target that tests map m: registry_native_test for a map whose
// regeneration runs a nested Bazel (bazel_format) or a module fold (module_merge), which read the
// native tools and module trees it alone declares, and registry_test for every other map.
func registryTargetOf(m manifest.Manifest) string {
	if m.BazelFormat || m.Kind == manifest.ModuleMerge {
		return registryNativeTarget
	}
	return registryTestTarget
}

func checkDeclared(t *testing.T) {
	t.Helper()
	path := runfile(t, "LEGION_REGISTRY_COMPARISON")
	data := readDeclared(t, path)
	switch data.State {
	case "none":
		t.Skip("this run has no base (CI_COMPARISON_KIND=none): no registry map is checked against a base")
	case "unset":
		t.Fatal("Bazel registry test requires LEGION_BASE_SHA or CI_COMPARISON_KIND=none; use go test for the local origin/main comparison")
	case "base":
		if data.Entries == nil || (data.Mode != "head" && data.Mode != "merged-range") {
			t.Fatalf("missing registry comparisons or unknown mode %q", data.Mode)
		}
	default:
		t.Fatalf("unknown registry comparison state %q", data.State)
	}
	target := os.Getenv(registryTargetEnv)
	if target != registryTestTarget && target != registryNativeTarget {
		t.Fatalf("%s is %q, not the target that runs: %s or %s", registryTargetEnv, target, registryTestTarget, registryNativeTarget)
	}
	// A target given the other's label would check the other's maps and skip its own.
	if running := strings.TrimLeft(os.Getenv("TEST_TARGET"), "@"); running != "" && running != target {
		t.Fatalf("%s names %s, and Bazel runs %s", registryTargetEnv, target, running)
	}

	ctx := t.Context()
	var r *gitx.Repo
	if data.ObjectFormat != "" {
		modules := ""
		if target == registryNativeTarget {
			modules = runfile(t, "LEGION_REGISTRY_MODULES")
		}
		setupMoveTools(t, modules)
		if target == registryNativeTarget {
			sealedBazel(t)
		}
		var stopBridge func() error
		ctx, stopBridge = tsbridge.With(tsbridge.WithTypeScript(ctx, runfile(t, "LEGION_REGISTRY_TYPESCRIPT")))
		t.Cleanup(func() {
			if err := stopBridge(); err != nil {
				t.Error(err)
			}
		})
		r = loadTrees(t, filepath.Join(filepath.Dir(path), "trees.pack"), data.ObjectFormat)
	}
	report, err := compareDeclared(ctx, r, data.Entries, target)
	if err != nil {
		failRegistry(t, err)
	}
	for _, problem := range report.Problems {
		t.Error(problem)
	}
	t.Logf("%s checked registry maps [%s] in %d %s comparisons", target, strings.Join(report.Moves, " "), len(data.Entries), data.Mode)
}

// compareDeclared regenerates each map that target tests (registryTargetOf), or every map where
// target is empty, and registry_test, or an empty target, checks that no merged map was edited.
func compareDeclared(ctx context.Context, r *gitx.Repo, entries []comparison, target string) (check.Report, error) {
	var report check.Report
	for _, entry := range entries {
		kept := splitPaths(entry.HeadIDs)
		added := manifest.AddedIDs(splitPaths(entry.BaseIDs), kept)
		if len(added) > 0 {
			if r == nil || entry.BaseTree == "" || entry.HeadTree == "" || entry.Base == "" || entry.Head == "" {
				return report, fmt.Errorf("new registry directories need complete base and head trees and their commit IDs")
			}
			moves, err := manifest.ReadOrdered(ctx, r, entry.HeadTree, entry.Head, entry.Base, added, func(tip, stop string) ([]byte, error) {
				log, ok := entry.Logs[tip+" "+stop]
				if !ok {
					return nil, fmt.Errorf("no declared registry ordering history for %s..%s", stop, tip)
				}
				return log, nil
			})
			if err != nil {
				return report, err
			}
			for _, move := range moves {
				if tested := registryTargetOf(move.Manifest); tested != registryTestTarget && tested != registryNativeTarget {
					report.Problems = append(report.Problems, fmt.Errorf("map %s is tested by neither %s nor %s", move.ID, registryTestTarget, registryNativeTarget))
					continue
				}
				if target != "" && registryTargetOf(move.Manifest) != target {
					continue
				}
				report.Moves = append(report.Moves, move.ID)
				if err := check.CheckRegeneratesTrees(ctx, r, entry.HeadTree, entry.BaseTree, move); err != nil {
					report.Problems = append(report.Problems, fmt.Errorf("registry entry %s against %s: %w", entry.Head, entry.Base, err))
				}
			}
		}
		if target == registryNativeTarget {
			continue
		}
		if err := check.CheckUneditedPaths(entry.Head, entry.Main, splitPaths(entry.MainIDs), kept, splitPaths(entry.Changed)); err != nil {
			report.Problems = append(report.Problems, err)
		}
	}
	return report, nil
}

// setupMoveTools puts the declared go and Bun first on PATH and runs go as declaredGo says, with
// the modules of the GOPROXY tree at modules.
func setupMoveTools(t *testing.T, modules string) {
	t.Helper()
	goBin, err := filepath.EvalSymlinks(runfile(t, "LEGION_REGISTRY_GO"))
	if err != nil {
		t.Fatal(err)
	}
	bun := runfile(t, "LEGION_REGISTRY_BUN")
	t.Setenv("PATH", strings.Join([]string{filepath.Dir(bun), filepath.Dir(goBin), os.Getenv("PATH")}, string(os.PathListSeparator)))
	t.Setenv("GOROOT", filepath.Dir(filepath.Dir(goBin)))
	declaredGo(t, modules)
}

// registryCPUs is the CPUs a nested build hands its actions.
const registryCPUs = "2"

var bazelTools = []string{"bazel", "buildozer", "buildifier"}

// sealedBazel gives the rest of the test the sealed nested Bazel of the head's module graph
// (@registry_head_bazel) with the declared buildozer and buildifier (sealedbazel.Setup), and returns
// the repository cache that Bazel writes. Those are the only bazelTools on PATH: each directory of
// PATH that holds one is left out, so a program the target does not declare is nowhere on PATH, and
// bazel_format refuses its map naming that program.
func sealedBazel(t *testing.T) string {
	t.Helper()
	var kept []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if !slices.ContainsFunc(bazelTools, func(name string) bool {
			_, err := os.Stat(filepath.Join(dir, name))
			return err == nil
		}) {
			kept = append(kept, dir)
		}
	}
	t.Setenv("PATH", strings.Join(kept, string(os.PathListSeparator)))
	declared := func(variable string) string {
		if os.Getenv(variable) == "" {
			return ""
		}
		return runfile(t, variable)
	}
	return sealedbazel.Setup(t, t.TempDir(), sealedbazel.Inputs{
		Bazel: declared("LEGION_REGISTRY_BAZEL"), Buildozer: declared("LEGION_REGISTRY_BUILDOZER"), Buildifier: declared("LEGION_REGISTRY_BUILDIFIER"),
		RepositoryCache: runfile(t, "LEGION_REGISTRY_REPOSITORY_CACHE"), Modules: runfile(t, "LEGION_REGISTRY_BAZEL_MODULES"), CPUs: registryCPUs,
	})
}

// declaredGo sets go's environment for the rest of the test: offline (GOPROXY=off, and GOSUMDB=off,
// since the downloader held the tree's bytes to the go.sum files that name them), with a module
// cache of its own that holds the modules of the GOPROXY tree at modules (bazel/go/module_proxy.bzl),
// or none where modules is empty or a file: the source of every module a module_merge map's go mod
// tidy reads. It clears the variables that send go past GOPROXY for the modules they name, as
// bazel/tools/with-tools.sh does, so a developer's own settings cannot.
func declaredGo(t *testing.T, modules string) {
	t.Helper()
	tmp := t.TempDir()
	cache := filepath.Join(tmp, "modcache")
	t.Setenv("GOCACHE", filepath.Join(tmp, "cache"))
	t.Setenv("GOMODCACHE", cache)
	t.Setenv("GOPATH", filepath.Join(tmp, "gopath"))
	t.Setenv("GOTOOLCHAIN", "local")
	t.Setenv("GOENV", "off")
	t.Setenv("GOPROXY", "off")
	t.Setenv("GOSUMDB", "off")
	for _, name := range []string{"GONOPROXY", "GOPRIVATE", "GONOSUMDB", "GOINSECURE"} {
		t.Setenv(name, "")
	}
	if err := seedModules(cache, modules); err != nil {
		t.Fatal(err)
	}
	goExe, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	// go leaves each module it extracts read-only, which TempDir's own cleanup cannot remove.
	t.Cleanup(func() {
		cmd := exec.Command(goExe, "clean", "-modcache")
		cmd.Env = append(os.Environ(), "GOMODCACHE="+cache, "GOFLAGS=")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("go clean -modcache: %v\n%s", err, out)
		}
	})
}

// seedModules links each file of the GOPROXY tree at modules into cache's download directory,
// whose layout is a GOPROXY's and is where go reads modules with GOPROXY=off. The directories are
// the cache's own, so go can write its lock and hash files beside the linked ones.
func seedModules(cache, modules string) error {
	if modules == "" {
		return nil
	}
	root, err := filepath.EvalSymlinks(modules)
	if err != nil {
		return err
	}
	if info, err := os.Stat(root); err != nil || !info.IsDir() {
		return err
	}
	download := filepath.Join(cache, "cache", "download")
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(download, rel), 0o755)
		}
		return os.Symlink(path, filepath.Join(download, rel))
	})
}

func loadTrees(t *testing.T, path, format string) *gitx.Repo {
	t.Helper()
	if format != "sha1" && format != "sha256" {
		t.Fatalf("unknown comparison object format %q", format)
	}
	pack, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := pack.Close(); err != nil {
			t.Error(err)
		}
	}()
	dir := t.TempDir()
	r := &gitx.Repo{Dir: dir, GitDir: dir}
	if _, err := r.Run(t.Context(), nil, "init", "--bare", "--template=", "--object-format="+format); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "git", "--git-dir="+dir, "index-pack", "--stdin")
	cmd.Dir = dir
	cmd.Stdin = pack
	cmd.Env = append(slices.DeleteFunc(os.Environ(), func(s string) bool { return strings.HasPrefix(s, "GIT_") }),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("read registry tree pack: %v\n%s", err, out)
	}
	return r
}

// Each map is tested by one of the package's two targets: a map whose regeneration runs a nested
// Bazel or a module fold by registry_native_test, the one that declares their tools, and every
// other map by registry_test, which a pull request's own run executes. Every kind, with and
// without bazel_format.
func TestRegistryTargetsTestEveryMap(t *testing.T) {
	for _, kind := range []manifest.Kind{manifest.FileRename, manifest.FileSplit, manifest.GoDeclExtract, manifest.ModuleMerge} {
		for _, bazelFormat := range []bool{false, true} {
			m := manifest.Manifest{ID: fmt.Sprintf("20261223000000-%s-bazel-format-%t", kind, bazelFormat), Kind: kind, BazelFormat: bazelFormat}
			got := registryTargetOf(m)
			if got != registryTestTarget && got != registryNativeTarget {
				t.Errorf("map %s is tested by neither %s nor %s: registryTargetOf names %q", m.ID, registryTestTarget, registryNativeTarget, got)
				continue
			}
			native := bazelFormat || kind == manifest.ModuleMerge
			if native && got != registryNativeTarget {
				t.Errorf("map %s runs native tools, and %s, which declares none, tests it", m.ID, got)
			}
			if !native && got != registryTestTarget {
				t.Errorf("map %s runs no native tools, and %s tests it in place of %s", m.ID, got, registryTestTarget)
			}
		}
	}
}
