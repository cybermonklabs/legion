package sqllint

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
	"github.com/sjawhar/envoy/internal/dispatch/tables/sqlsites"
	"github.com/sjawhar/envoy/testcheckout"
)

// exportImporter imports each package from the export data that go_export_data declares.
func exportImporter(srcdir, manifest string, fset *token.FileSet) (types.Importer, error) {
	encoded, err := os.ReadFile(filepath.Join(srcdir, manifest))
	if err != nil {
		return nil, err
	}
	var exports struct {
		Packages map[string]string `json:"packages"`
		Stdlib   string            `json:"stdlib"`
	}
	if err := json.Unmarshal(encoded, &exports); err != nil {
		return nil, err
	}
	return importer.ForCompiler(fset, "gc", func(name string) (io.ReadCloser, error) {
		if file, ok := exports.Packages[name]; ok {
			return os.Open(filepath.Join(srcdir, file))
		}
		pattern := filepath.Join(srcdir, exports.Stdlib, runtime.GOOS+"_"+runtime.GOARCH+"*", name+".a")
		files, err := filepath.Glob(pattern)
		if err != nil {
			return nil, err
		}
		if len(files) != 1 {
			return nil, fmt.Errorf("found %d compiled archives for %s, want exactly one", len(files), name)
		}
		return os.Open(files[0])
	}), nil
}

type checked struct {
	files   []*ast.File
	info    *types.Info
	ignored int
}

// checkPackage type-checks the files that a build of this platform reads in dir.
func checkPackage(root, dir string, fset *token.FileSet, imports types.Importer) (checked, error) {
	match, err := build.ImportDir(filepath.Join(root, dir), 0)
	var none *build.NoGoError
	if errors.As(err, &none) {
		return checked{ignored: len(match.IgnoredGoFiles)}, nil
	}
	if err != nil {
		return checked{}, err
	}
	result := checked{ignored: len(match.IgnoredGoFiles), info: &types.Info{
		Types:      map[ast.Expr]types.TypeAndValue{},
		Defs:       map[*ast.Ident]types.Object{},
		Uses:       map[*ast.Ident]types.Object{},
		Selections: map[*ast.SelectorExpr]*types.Selection{},
	}}
	for _, name := range match.GoFiles {
		file, err := parser.ParseFile(fset, filepath.Join(root, dir, name), nil, parser.SkipObjectResolution)
		if err != nil {
			return checked{}, err
		}
		result.files = append(result.files, file)
	}
	rel, _ := tables.EnvoyRel(dir)
	config := types.Config{Importer: imports}
	if _, err := config.Check(path.Join("github.com/sjawhar/envoy", rel), fset, result.files, result.info); err != nil {
		return checked{}, fmt.Errorf("type-check %s: %w", dir, err)
	}
	return result, nil
}

func TestMeasure(t *testing.T) {
	start := time.Now()
	srcdir := os.Getenv("TEST_SRCDIR")
	root := filepath.Join(testcheckout.Dir(t), "../../../../../..")
	set, err := tables.Load(os.DirFS(root))
	if err != nil {
		t.Fatal(err)
	}
	if len(set.ModuleClaims()) == 0 {
		t.Fatalf("the module notes below %s claim nothing", root)
	}
	for _, claim := range set.ModuleClaims() {
		if _, ok := tables.EnvoyRel(claim.Path); !ok || strings.HasSuffix(claim.Path, "_test.go") || tables.IsTestSupport(claim.Path) {
			continue
		}
		if found, err := filepath.Glob(filepath.Join(root, claim.Path)); err != nil || len(found) == 0 {
			t.Errorf("%s.md claims %s, which this test's files do not hold: %v", claim.Note, claim.Path, err)
		}
	}
	tree, err := set.TreePackages()
	if err != nil {
		t.Fatal(err)
	}
	scanner, err := sqlsites.NewScanner(root)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("records and notes: %.2fs", time.Since(start).Seconds())

	fset := token.NewFileSet()
	imports, err := exportImporter(srcdir, os.Getenv("SQLLINT_EXPORTS"), fset)
	if err != nil {
		t.Fatal(err)
	}
	var loading, scanning time.Duration
	var packages, files, ignored, sites, lines int
	rules := map[string]int{}
	required := map[string]bool{
		"packages/envoy/internal/cistore/marks.go":        false,
		"packages/envoy/internal/cistore/reader.go":       false,
		"packages/envoy/internal/cistore/verify_watch.go": false,
	}
	checkedEval := false
	for _, pkg := range tree {
		if tables.IsTestSupport(pkg.Dir) {
			continue
		}
		held := 0
		for _, name := range pkg.Files {
			if !tables.IsNonTestGo(name) {
				continue
			}
			module, err := set.ModuleOf(path.Join(pkg.Dir, name))
			if err != nil {
				t.Fatal(err)
			}
			if module != "" {
				held++
			}
		}
		if held == 0 {
			continue
		}
		at := time.Now()
		result, err := checkPackage(root, pkg.Dir, fset, imports)
		loading += time.Since(at)
		if err != nil {
			t.Error(err)
			continue
		}
		ignored += result.ignored
		if len(result.files) == 0 {
			t.Logf("no file of %s is in this platform's build", pkg.Dir)
			continue
		}
		packages++
		for _, file := range result.files {
			name, err := filepath.Rel(root, fset.PositionFor(file.Pos(), false).Filename)
			if err != nil {
				t.Fatal(err)
			}
			name = filepath.ToSlash(name)
			owner, err := set.ModuleOf(name)
			if err != nil {
				t.Fatal(err)
			}
			if owner == "" {
				continue
			}
			files++
			if _, needed := required[name]; needed {
				required[name] = true
			}
			checkedEval = checkedEval || path.Dir(name) == "packages/envoy/going/eval"
		}
		at = time.Now()
		scan, err := scanner.Scan(fset, result.files, result.info, false)
		scanning += time.Since(at)
		if err != nil {
			t.Error(err)
			continue
		}
		for key, allowance := range scan.Baseline() {
			lines++
			rules[key.Rule]++
			sites += allowance.Sites
		}
	}
	if packages == 0 || files == 0 {
		t.Fatalf("the run read %d packages and %d files", packages, files)
	}
	if !checkedEval {
		t.Error("the run did not type-check packages/envoy/going/eval")
	}
	for name, checked := range required {
		if !checked {
			t.Errorf("the run did not type-check %s", name)
		}
	}
	t.Logf("modules=%d going/eval=%t internal/cistore=%v", len(set.Modules), checkedEval, required)
	var usage syscall.Rusage
	if err := syscall.Getrusage(syscall.RUSAGE_SELF, &usage); err != nil {
		t.Fatal(err)
	}
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	for line := range strings.Lines(string(status)) {
		if strings.HasPrefix(line, "VmHWM") || strings.HasPrefix(line, "VmRSS") {
			t.Log(strings.TrimSpace(line))
		}
	}
	var memory runtime.MemStats
	runtime.ReadMemStats(&memory)
	t.Logf("packages=%d files=%d files outside this build=%d findings=%d lines=%d by rule=%v", packages, files, ignored, sites, lines, rules)
	t.Logf("type-check=%.2fs scan=%.2fs whole=%.2fs", loading.Seconds(), scanning.Seconds(), time.Since(start).Seconds())
	t.Logf("cpu user=%.2fs system=%.2fs GOMAXPROCS=%d maxrss=%d MiB heap from the OS=%d MiB",
		time.Duration(usage.Utime.Nano()).Seconds(), time.Duration(usage.Stime.Nano()).Seconds(), runtime.GOMAXPROCS(0), usage.Maxrss>>10, memory.Sys>>20)
}
