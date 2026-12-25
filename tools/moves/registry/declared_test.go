package registry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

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
	report, err := compareDeclared(ctx, t.Logf, r, data.Entries)
	if err != nil {
		failRegistry(t, err)
	}
	for _, problem := range report.Problems {
		t.Error(problem)
	}
	t.Logf("checked registry maps [%s] in %d %s comparisons", strings.Join(report.Moves, " "), len(data.Entries), data.Mode)
}

func compareDeclared(ctx context.Context, logf func(string, ...any), r *gitx.Repo, entries []comparison) (check.Report, error) {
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
				problem, err := importsOutsideStandardLibrary(ctx, logf, r, move)
				if err != nil {
					return report, err
				}
				if problem == nil {
					problem = check.CheckRegeneratesTrees(ctx, r, entry.HeadTree, entry.BaseTree, move)
				}
				if problem != nil {
					report.Problems = append(report.Problems, fmt.Errorf("registry entry %s against %s: %w", entry.Head, entry.Base, problem))
				}
			}
		}
		if err := check.CheckUneditedPaths(entry.Head, entry.Main, splitPaths(entry.MainIDs), kept, splitPaths(entry.Changed)); err != nil {
			report.Problems = append(report.Problems, err)
		}
	}
	return report, nil
}

func importsOutsideStandardLibrary(ctx context.Context, logf func(string, ...any), r *gitx.Repo, m manifest.Loaded) (problem, err error) {
	start := time.Now()
	entries, err := r.LsTree(ctx, m.Registry)
	if err != nil {
		return nil, err
	}
	var goFiles []gitx.Entry
	var oids []string
	for _, e := range entries {
		if e.Type == "blob" && strings.HasSuffix(e.Path, ".go") {
			goFiles, oids = append(goFiles, e), append(oids, e.OID)
		}
	}
	sources, err := r.Blobs(ctx, oids)
	if err != nil {
		return nil, err
	}
	var imports, unparsed []string
	files := token.NewFileSet()
	for _, e := range goFiles {
		file, err := parser.ParseFile(files, e.Path, sources[e.OID], parser.ImportsOnly)
		if err != nil {
			unparsed = append(unparsed, err.Error())
			continue
		}
		for _, spec := range file.Imports {
			at := files.Position(spec.Path.Pos()).String()
			path, err := strconv.Unquote(spec.Path.Value)
			if err != nil {
				return nil, fmt.Errorf("map %s: %s: import %s: %w", m.ID, at, spec.Path.Value, err)
			}
			switch {
			case standardLibrary.public[path]:
			case path == "C":
				imports = append(imports, `"C" (cgo, `+at+")")
			default:
				imports = append(imports, path+" ("+at+")")
			}
		}
	}
	logf("scanned map %s's %d Go files for imports in %s", m.ID, len(goFiles), time.Since(start).Round(time.Microsecond))
	var problems []error
	if len(imports) > 0 {
		problems = append(problems, fmt.Errorf("map %s imports %s, outside the standard library: the registry test runs a map's Go splitter and joiner offline, "+
			"with the standard library alone, so they import only the standard library (tools/moves/README.md)", m.ID, strings.Join(imports, ", ")))
	}
	if len(unparsed) > 0 {
		problems = append(problems, fmt.Errorf("map %s holds Go files that do not parse, so the registry test cannot read their imports: %s", m.ID, strings.Join(unparsed, "; ")))
	}
	return errors.Join(problems...), nil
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
	cache := filepath.Join(t.TempDir(), "cache")
	if err := linkTree(runfile(t, "LEGION_REGISTRY_GO_STDLIB"), cache); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "trim.txt"), []byte(strconv.FormatInt(time.Now().Unix(), 10)+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GOCACHE", cache)
	t.Setenv("CGO_ENABLED", "0")
	standardLibrary.once.Do(func() {
		start := time.Now()
		standardLibrary.public, standardLibrary.err = servesStandardLibrary(t.Context(), filepath.Dir(cache))
		t.Logf("go list checked the seeded GOCACHE against the public standard library in %s", time.Since(start).Round(time.Millisecond))
	})
	if standardLibrary.err != nil {
		t.Fatal(standardLibrary.err)
	}
}

var standardLibrary struct {
	once   sync.Once
	public map[string]bool
	err    error
}

func goList(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "go", append([]string{"list"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOPROXY=off", "GOSUMDB=off", "GOWORK=off",
		"GOFLAGS="+strings.TrimSpace(os.Getenv("GOFLAGS")+" -trimpath"))
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("go list %s: %w\n%s", args[0], err, stderr.String())
	}
	return out, nil
}

func publicStandardLibrary(ctx context.Context, dir string) (map[string]bool, error) {
	out, err := goList(ctx, dir, "-e", "-json=ImportPath,Error", "std")
	if err != nil {
		return nil, err
	}
	public := map[string]bool{}
	decoder := json.NewDecoder(bytes.NewReader(out))
	for {
		var pkg struct {
			ImportPath string
			Error      *struct{ Err string }
		}
		if err := decoder.Decode(&pkg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("read go list -e -json std: %w", err)
		}
		if strings.HasPrefix(pkg.ImportPath, "vendor/") || slices.Contains(strings.Split(pkg.ImportPath, "/"), "internal") {
			continue
		}
		if pkg.Error != nil {
			return nil, fmt.Errorf("the standard library that a map can import does not load: %s: %s: the declared Go SDK (LEGION_REGISTRY_GO) cannot build it, "+
				"so a map's go run that imports it fails and the test cannot check that the seeded GOCACHE serves it", pkg.ImportPath, pkg.Error.Err)
		}
		public[pkg.ImportPath] = true
	}
	return public, nil
}

func servesStandardLibrary(ctx context.Context, dir string) (map[string]bool, error) {
	public, err := publicStandardLibrary(ctx, dir)
	if err != nil {
		return nil, err
	}
	out, err := goList(ctx, dir, append([]string{"-deps", "-f", "{{if .Stale}}{{.ImportPath}}:{{.StaleReason}}{{end}}"}, slices.Sorted(maps.Keys(public))...)...)
	if err != nil {
		return nil, err
	}
	stale := strings.FieldsFunc(string(out), func(c rune) bool { return c == '\n' })
	if len(stale) > 0 {
		path, reason, _ := strings.Cut(stale[0], ":")
		return nil, fmt.Errorf("the seeded GOCACHE does not serve the standard library that a map can import: %d packages are stale, first %s (%s): "+
			"the declared prebuilt standard library (LEGION_REGISTRY_GO_STDLIB) is missing or is not a -trimpath, CGO_ENABLED=0 build for this Go, "+
			"so each map's go run would compile the standard library", len(stale), path, reason)
	}
	return public, nil
}

func declaredGo(t *testing.T, modules string) {
	t.Helper()
	tmp := t.TempDir()
	cache := filepath.Join(tmp, "modcache")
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
	info, err := os.Stat(modules)
	if err != nil {
		return err
	}
	if info.Mode().IsRegular() && info.Size() == 0 {
		return nil
	}
	return linkTree(modules, filepath.Join(cache, "cache", "download"))
}

func linkTree(from, to string) error {
	root, err := filepath.EvalSymlinks(from)
	if err != nil {
		return err
	}
	info, err := os.Stat(root)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("link the tree %s into %s: it is not a directory", from, to)
	}
	return filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(to, rel), 0o755)
		}
		return os.Symlink(path, filepath.Join(to, rel))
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
