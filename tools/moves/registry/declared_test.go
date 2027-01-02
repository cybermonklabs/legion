package registry_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/tools/moves/internal/check"
	"github.com/sjawhar/legion/tools/moves/internal/gitx"
	"github.com/sjawhar/legion/tools/moves/internal/manifest"
	"github.com/sjawhar/legion/tools/moves/internal/refuse"
	"github.com/sjawhar/legion/tools/moves/internal/sealedbazel"
	"github.com/sjawhar/legion/tools/moves/internal/transform"
	"github.com/sjawhar/legion/tools/moves/internal/tsbridge"
)

type comparison struct {
	Base         string
	Head         string
	Main         string
	BaseIDs      []byte `json:"base_ids"`
	HeadIDs      []byte `json:"head_ids"`
	MainIDs      []byte `json:"main_ids"`
	Changed      []byte
	BaseTree     string `json:"base_tree"`
	HeadTree     string `json:"head_tree"`
	Logs         map[string][]byte
	PatchesBases []string `json:"patches_bases"`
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

const (
	registryTestTarget   = "//tools/moves/registry:registry_test_shard_1"
	registryFoldTarget   = "//tools/moves/registry:registry_fold_test"
	registryFormatTarget = "//tools/moves/registry:registry_format_test"
)

var registryTargets = []string{registryTestTarget, registryFoldTarget, registryFormatTarget}

func registryTargetOf(m manifest.Manifest) string {
	switch {
	case m.BazelFormat:
		return registryFormatTarget
	case m.Kind == manifest.ModuleMerge:
		return registryFoldTarget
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
	target := strings.TrimLeft(os.Getenv("TEST_TARGET"), "@")
	if !slices.Contains(registryTargets, target) {
		t.Fatalf("Bazel runs %q (TEST_TARGET), which is none of %s", target, strings.Join(registryTargets, ", "))
	}

	ctx := t.Context()
	var r *gitx.Repo
	if data.ObjectFormat != "" {
		r = loadTrees(t, filepath.Dir(path), data.ObjectFormat)
	}
	if target == registryFormatTarget {
		checkFormatReport(t, r, data)
		return
	}
	if r != nil {
		modules := ""
		if target != registryTestTarget {
			modules = runfile(t, "LEGION_REGISTRY_MODULES")
		}
		setupMoveTools(t, modules)
		ctx = withGoPrograms(t, withDeclaredTypeScript(t))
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

func withDeclaredTypeScript(t *testing.T) context.Context {
	t.Helper()
	ctx, stopBridge := tsbridge.With(tsbridge.WithTypeScript(t.Context(), runfile(t, "LEGION_REGISTRY_TYPESCRIPT")))
	t.Cleanup(func() {
		if err := stopBridge(); err != nil {
			t.Error(err)
		}
	})
	return ctx
}

func withGoPrograms(t *testing.T, ctx context.Context) context.Context {
	t.Helper()
	ctx, remove, err := transform.WithGoPrograms(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := remove(); err != nil {
			t.Error(err)
		}
	})
	return ctx
}

func addedMoves(ctx context.Context, r *gitx.Repo, entry comparison) ([]manifest.Loaded, error) {
	added := manifest.AddedIDs(splitPaths(entry.BaseIDs), splitPaths(entry.HeadIDs))
	if len(added) == 0 {
		return nil, nil
	}
	if r == nil || entry.BaseTree == "" || entry.HeadTree == "" || entry.Base == "" || entry.Head == "" {
		return nil, fmt.Errorf("new registry directories need complete base and head trees and their commit IDs")
	}
	moves, err := manifest.ReadOrdered(ctx, r, entry.HeadTree, entry.Head, entry.Base, added, func(tip, stop string) ([]byte, error) {
		log, ok := entry.Logs[tip+" "+stop]
		if !ok {
			return nil, fmt.Errorf("no declared registry ordering history for %s..%s", stop, tip)
		}
		return log, nil
	})
	if err != nil {
		return nil, err
	}
	for _, move := range moves {
		if len(move.Patches) > 0 && !slices.Contains(entry.PatchesBases, move.PatchesBase) {
			file := refuse.Path(move.Dir + "/manifest.json")
			return nil, &refuse.Refusal{
				Kind:    "bad-move-map",
				Subject: file,
				Reason:  fmt.Sprintf("patches_base %s is not a commit of main: a squash merge leaves a commit of the move's own branch out of main", move.PatchesBase),
				Next:    "fix " + file + " and run the command again",
			}
		}
	}
	return moves, nil
}

// mapsAtOnce is how many maps compareDeclared checks beside each other, and the cpu tag of the target.
const mapsAtOnce = 4

func compareDeclared(ctx context.Context, r *gitx.Repo, entries []comparison, target string) (report check.Report, err error) {
	var checks sync.WaitGroup
	slots := make(chan struct{}, mapsAtOnce)
	var found []*error
	defer func() {
		checks.Wait()
		for _, problem := range found {
			if *problem != nil {
				report.Problems = append(report.Problems, *problem)
			}
		}
	}()
	for _, entry := range entries {
		moves, err := addedMoves(ctx, r, entry)
		if err != nil {
			return report, err
		}
		for _, move := range moves {
			if tested := registryTargetOf(move.Manifest); !slices.Contains(registryTargets, tested) {
				problem := fmt.Errorf("map %s is tested by none of %s", move.ID, strings.Join(registryTargets, ", "))
				found = append(found, &problem)
				continue
			}
			if target != "" && registryTargetOf(move.Manifest) != target {
				continue
			}
			report.Moves = append(report.Moves, move.ID)
			problem := new(error)
			found = append(found, problem)
			checks.Go(func() {
				slots <- struct{}{}
				defer func() { <-slots }()
				if err := check.CheckRegeneratesTrees(ctx, r, entry.HeadTree, entry.BaseTree, move); err != nil {
					*problem = fmt.Errorf("registry entry %s against %s: %w", entry.Head, entry.Base, err)
				}
			})
		}
		if target != "" && target != registryTestTarget {
			continue
		}
		edited := check.CheckUneditedPaths(entry.Head, entry.Main, splitPaths(entry.MainIDs), splitPaths(entry.HeadIDs), splitPaths(entry.Changed))
		found = append(found, &edited)
	}
	return report, nil
}

func setupMoveTools(t *testing.T, modules string) {
	t.Helper()
	goBin, err := filepath.EvalSymlinks(runfile(t, "LEGION_REGISTRY_GO"))
	if err != nil {
		t.Fatal(err)
	}
	bun := runfile(t, "LEGION_REGISTRY_BUN")
	biome := runfile(t, "LEGION_REGISTRY_BIOME")
	biomeDir := t.TempDir()
	if err := os.Symlink(biome, filepath.Join(biomeDir, "biome")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", strings.Join([]string{biomeDir, filepath.Dir(bun), filepath.Dir(goBin), os.Getenv("PATH")}, string(os.PathListSeparator)))
	t.Setenv("GOROOT", filepath.Dir(filepath.Dir(goBin)))
	declaredGo(t, modules)
}

const registryCPUs = "2"

var bazelTools = []string{"bazel", "buildozer", "buildifier"}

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
		DiskCache: declared("LEGION_REGISTRY_GAZELLE_CACHE"), Vendor: declared("LEGION_REGISTRY_GAZELLE_VENDOR"),
	})
}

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
	t.Cleanup(func() {
		cmd := exec.Command(goExe, "clean", "-modcache")
		cmd.Env = append(os.Environ(), "GOMODCACHE="+cache, "GOFLAGS=")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("go clean -modcache: %v\n%s", err, out)
		}
	})
}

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

func loadTrees(t *testing.T, declared, format string) *gitx.Repo {
	t.Helper()
	if format != "sha1" && format != "sha256" {
		t.Fatalf("unknown comparison object format %q", format)
	}
	dir := t.TempDir()
	r := &gitx.Repo{Dir: dir, GitDir: dir}
	if _, err := r.Run(t.Context(), nil, "init", "--bare", "--template=", "--object-format="+format); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"trees.pack", "trees.idx"} {
		if err := copyFile(filepath.Join(declared, name), filepath.Join(dir, "objects", "pack", "pack-"+name)); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func copyFile(from, to string) error {
	in, err := os.Open(from)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(to)
	if err != nil {
		return err
	}
	_, err = io.Copy(out, in)
	return errors.Join(err, out.Close())
}

func TestRegistryTargetsTestEveryMap(t *testing.T) {
	for _, kind := range []manifest.Kind{manifest.FileRename, manifest.FileSplit, manifest.GoDeclExtract, manifest.ModuleMerge} {
		for _, bazelFormat := range []bool{false, true} {
			m := manifest.Manifest{ID: fmt.Sprintf("20261223000000-%s-bazel-format-%t", kind, bazelFormat), Kind: kind, BazelFormat: bazelFormat}
			got := registryTargetOf(m)
			if !slices.Contains(registryTargets, got) {
				t.Errorf("map %s is tested by none of %s: registryTargetOf names %q", m.ID, strings.Join(registryTargets, ", "), got)
				continue
			}
			switch {
			case bazelFormat && got != registryFormatTarget:
				t.Errorf("map %s runs a nested Bazel, and %s, which declares none, tests it", m.ID, got)
			case !bazelFormat && kind == manifest.ModuleMerge && got != registryFoldTarget:
				t.Errorf("map %s folds modules, and %s tests it in place of %s, which declares their module tree", m.ID, got, registryFoldTarget)
			case !bazelFormat && kind != manifest.ModuleMerge && got != registryTestTarget:
				t.Errorf("map %s runs no native tool, and %s tests it in place of %s", m.ID, got, registryTestTarget)
			}
		}
	}
}
