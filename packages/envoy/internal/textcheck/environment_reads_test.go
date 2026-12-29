package textcheck

//ci:reads packages/envoy/cmd/intake-receiver/*.go !**/*_test.go TestNoReaderBypassesTheSettingsTable environmentReads walks the receiver command
//ci:reads packages/envoy/internal/intake/**/*.go !**/*_test.go !**/testdata/** TestNoReaderBypassesTheSettingsTable environmentReads walks receiver packages

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

const (
	benchtimeImport       = "github.com/sjawhar/envoy/internal/dispatch/benchtime"
	genbytealgImport      = "github.com/sjawhar/envoy/internal/dispatch/pmdoc/genbytealg"
	mergewindowtestImport = "github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	processestestImport   = "github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	refstestImport        = "github.com/sjawhar/envoy/internal/dispatch/refs/refstest"
	storetestImport       = "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	telemetrytestImport   = "github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	xidwindowtestImport   = "github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

var testSupport = map[string]string{
	benchtimeImport:       "dispatch/benchtime/",
	genbytealgImport:      "dispatch/pmdoc/genbytealg/",
	mergewindowtestImport: "dispatch/mergewindow/mergewindowtest/",
	processestestImport:   "dispatch/processes/processestest/",
	refstestImport:        "dispatch/refs/refstest/",
	storetestImport:       "store/storetest/",
	telemetrytestImport:   "telemetry/telemetrytest/",
	xidwindowtestImport:   "dispatch/xidwindowtest/",
}

var environmentReaders = map[string][]string{
	"os":      {"Getenv", "LookupEnv", "Environ", "ExpandEnv"},
	"syscall": {"Getenv", "Environ"},
}

func environmentReads(roots ...string) (reads, supportImporters []string, err error) {
	return environmentReadsFrom(".", roots...)
}

func environmentReadsFrom(checkerDir string, roots ...string) (reads, supportImporters []string, err error) {
	checkerDir, err = filepath.Abs(checkerDir)
	if err != nil {
		return nil, nil, err
	}
	readers := slices.Sorted(maps.Keys(environmentReaders))
	supports := slices.Sorted(maps.Keys(testSupport))
	_, walkErr := goFiles(roots, false, func(at string, file *ast.File, fileSet *token.FileSet) {
		for _, importPath := range supports {
			if strings.Contains(filepath.ToSlash(at), testSupport[importPath]) {
				return
			}
		}
		for _, importPath := range supports {
			if len(importNames(file, importPath)) > 0 {
				absolute, pathErr := filepath.Abs(at)
				if pathErr != nil {
					err = errors.Join(err, pathErr)
					return
				}
				relative, pathErr := filepath.Rel(checkerDir, absolute)
				if pathErr != nil {
					err = errors.Join(err, pathErr)
					return
				}
				repoDir := path.Join("packages/envoy/internal/textcheck", filepath.ToSlash(filepath.Dir(relative)))
				if !isTestSupport(repoDir) {
					supportImporters = append(supportImporters, at)
				}
				break
			}
		}
		packages := map[string]string{}
		for _, importPath := range readers {
			for name := range importNames(file, importPath) {
				if name == "." {
					reads = append(reads, filepath.ToSlash(at)+" import . "+importPath)
				}
				packages[name] = importPath
			}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			selector, ok := node.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, ok := selector.X.(*ast.Ident)
			if !ok {
				return true
			}
			if importPath, ok := packages[pkg.Name]; ok && slices.Contains(environmentReaders[importPath], selector.Sel.Name) {
				position := fileSet.Position(selector.Pos())
				reads = append(reads, filepath.ToSlash(position.Filename)+" "+importPath+"."+selector.Sel.Name)
			}
			return true
		})
	})
	if err = errors.Join(err, walkErr); err != nil {
		return nil, nil, err
	}
	return reads, supportImporters, nil
}

func isTestSupport(dir string) bool {
	for dir = path.Clean(dir); dir != "." && dir != "/"; dir = path.Dir(dir) {
		if strings.HasSuffix(path.Base(dir), "test") {
			return true
		}
		switch dir {
		case "packages/envoy/internal/dispatch/testlimits", "packages/envoy/internal/dispatch/benchtime", "packages/envoy/internal/tests3":
			return true
		}
	}
	return false
}

func goFiles(roots []string, shallow bool, each func(at string, file *ast.File, fileSet *token.FileSet)) (read int, err error) {
	fileSet := token.NewFileSet()
	for _, root := range roots {
		err = filepath.WalkDir(root, func(at string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() {
				if at != root && (shallow || entry.Name() == "testdata" || entry.Name() == "node_modules") {
					return filepath.SkipDir
				}
				return nil
			}
			if !strings.HasSuffix(at, ".go") || strings.HasSuffix(at, "_test.go") {
				return nil
			}
			file, err := parser.ParseFile(fileSet, at, nil, parser.SkipObjectResolution)
			if err != nil {
				return err
			}
			read++
			each(at, file, fileSet)
			return nil
		})
		if err != nil {
			return read, fmt.Errorf("walk %s: %w", root, err)
		}
	}
	return read, nil
}

func importNames(file *ast.File, importPath string) map[string]bool {
	names := map[string]bool{}
	for _, spec := range file.Imports {
		if written, _ := strconv.Unquote(spec.Path.Value); written != importPath {
			continue
		}
		if spec.Name == nil {
			names[path.Base(importPath)] = true
		} else {
			names[spec.Name.Name] = true
		}
	}
	return names
}

func TestNoReaderBypassesTheSettingsTable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		roots, allowed []string
	}{
		{"dispatch", []string{"../../cmd/dispatch", "../dispatch"}, []string{"../../cmd/dispatch/settings.go os.LookupEnv", "../../cmd/dispatch/settings.go os.Environ"}},
		{"receiver", []string{"../../cmd/intake-receiver", "../intake"}, []string{"../../cmd/intake-receiver/main.go os.Environ"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			reads, supportImporters, err := environmentReads(row.roots...)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(reads, row.allowed) {
				t.Errorf("environment reads outside the settings table: %q, want only %q", reads, row.allowed)
			}
			if len(supportImporters) > 0 {
				t.Errorf("non-test files import environment-reading test support: %q", supportImporters)
			}
		})
	}
}

func TestTheGuardSeparatesTestSupportFromItsProductionImporters(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		directory, importPath string
	}{
		{"dispatch/benchtime", "github.com/sjawhar/envoy/internal/dispatch/benchtime"},
		{"dispatch/processes/processestest", "github.com/sjawhar/envoy/internal/dispatch/processes/processestest"},
	} {
		t.Run(row.directory, func(t *testing.T) {
			root := t.TempDir()
			writeFile(t, filepath.Join(root, row.directory, "support.go"), `package support
import "os"
import _ "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
var read = os.Getenv
`)
			for _, name := range []string{"", "support ", "_ ", ". "} {
				t.Run(strconv.Quote(name), func(t *testing.T) {
					at := writeFile(t, filepath.Join(root, "dispatch/server.go"), "package dispatch\nimport "+name+strconv.Quote(row.importPath)+"\n")
					reads, supportImporters, err := environmentReads(root)
					if err != nil {
						t.Fatal(err)
					}
					if len(reads) > 0 {
						t.Errorf("environment reads: %q, want none outside test support", reads)
					}
					if !slices.Equal(supportImporters, []string{at}) {
						t.Errorf("test support importers: %q, want only %q", supportImporters, at)
					}
				})
			}
		})
	}
}

func writeFile(t *testing.T, at, contents string) string {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(at, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return at
}
