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

	ctx := t.Context()
	var r *gitx.Repo
	if data.ObjectFormat != "" {
		setupMoveTools(t, runfile(t, "LEGION_REGISTRY_MODULES"))
		var stopBridge func() error
		ctx, stopBridge = tsbridge.With(tsbridge.WithTypeScript(ctx, runfile(t, "LEGION_REGISTRY_TYPESCRIPT")))
		t.Cleanup(func() {
			if err := stopBridge(); err != nil {
				t.Error(err)
			}
		})
		r = loadTrees(t, filepath.Join(filepath.Dir(path), "trees.pack"), data.ObjectFormat)
	}
	report, err := compareDeclared(ctx, r, data.Entries, filepath.Dir(path))
	if err != nil {
		failRegistry(t, err)
	}
	for _, problem := range report.Problems {
		t.Error(problem)
	}
	t.Logf("checked registry maps [%s] in %d %s comparisons", strings.Join(report.Moves, " "), len(data.Entries), data.Mode)
}

func compareDeclared(ctx context.Context, r *gitx.Repo, entries []comparison, programs string) (check.Report, error) {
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
				report.Moves = append(report.Moves, move.ID)
				prebuilt, err := withPrograms(programs, move)
				if err == nil {
					err = check.CheckRegeneratesTrees(ctx, r, entry.HeadTree, entry.BaseTree, prebuilt.Loaded)
					if err != nil {
						err = prebuilt.restore(err)
					}
				}
				if err != nil {
					report.Problems = append(report.Problems, fmt.Errorf("registry entry %s against %s: %w", entry.Head, entry.Base, err))
				}
			}
		}
		if err := check.CheckUneditedPaths(entry.Head, entry.Main, splitPaths(entry.MainIDs), kept, splitPaths(entry.Changed)); err != nil {
			report.Problems = append(report.Problems, err)
		}
	}
	return report, nil
}

type prebuiltMap struct {
	manifest.Loaded
	commands *strings.Replacer
}

type commandError struct {
	error
	commands *strings.Replacer
}

func (e commandError) Error() string { return e.commands.Replace(e.error.Error()) }

func (e commandError) Unwrap() error { return e.error }

func (m prebuiltMap) restore(err error) error {
	return commandError{error: err, commands: m.commands}
}

func withPrograms(programs string, m manifest.Loaded) (prebuiltMap, error) {
	var commands []string
	for _, role := range []struct {
		name string
		argv *[]string
	}{{"splitter", &m.Splitter}, {"joiner", &m.Joiner}} {
		argv := *role.argv
		if len(argv) == 0 || argv[0] != "go" {
			continue
		}
		command := strings.Join(argv, " ")
		n := 2
		for n < len(argv) && strings.HasSuffix(argv[n], ".go") {
			n++
		}
		key := m.Registry + "-" + role.name
		program := filepath.Join(programs, "program-"+key)
		if _, err := os.Stat(program); len(argv) < 3 || argv[1] != "run" || n == 2 || err != nil {
			return prebuiltMap{}, fmt.Errorf("no program built for the %s of map %s (%s): the registry test runs a Go %s only as the program Bazel builds from `go run <files> <arguments>`, each file named once, a plain name beside manifest.json that starts with no '-' and names no test, GOOS or GOARCH; each file must parse, import no \"C\", hold no //go:embed directive and at most one //go:build line above its package clause, naming no Go version (tools/moves/README.md)", role.name, m.ID, command, role.name)
		}
		raw, err := os.ReadFile(filepath.Join(programs, "programs.json"))
		if err != nil {
			return prebuiltMap{}, err
		}
		var order map[string][]string
		if err := json.Unmarshal(raw, &order); err != nil {
			return prebuiltMap{}, err
		}
		if built, named := order[key], argv[2:n]; !slices.Equal(built, named) {
			return prebuiltMap{}, fmt.Errorf("the program built for the %s of map %s (%s) comes from %v, not from the files its command names, %v", role.name, m.ID, command, built, named)
		}
		*role.argv = append([]string{program}, argv[n:]...)
		commands = append(commands, strings.Join(*role.argv, " "), command)
	}
	return prebuiltMap{Loaded: m, commands: strings.NewReplacer(commands...)}, nil
}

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
