package textcheck

//ci:reads packages/envoy/cmd/intake-receiver/*.go !**/*_test.go TestNoReaderBypassesTheSettingsTable environmentReads walks the receiver command
//ci:reads packages/envoy/internal/intake/**/*.go !**/*_test.go !**/testdata/** TestNoReaderBypassesTheSettingsTable environmentReads walks receiver packages

import (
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
	benchtimeImport     = "github.com/sjawhar/envoy/internal/dispatch/benchtime"
	processestestImport = "github.com/sjawhar/envoy/internal/dispatch/processes/processestest"
	storetestImport     = "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	telemetrytestImport = "github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	xidwindowtestImport = "github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

var testSupport = map[string]string{
	benchtimeImport:     "dispatch/benchtime/",
	processestestImport: "processes/processestest/",
	storetestImport:     "store/storetest/",
	telemetrytestImport: "telemetry/telemetrytest/",
	xidwindowtestImport: "dispatch/xidwindowtest/",
}

var environmentReaders = map[string][]string{
	"os":      {"Getenv", "LookupEnv", "Environ", "ExpandEnv"},
	"syscall": {"Getenv", "Environ"},
}

func environmentReads(roots ...string) (reads, supportImporters []string, err error) {
	readers := slices.Sorted(maps.Keys(environmentReaders))
	supports := slices.Sorted(maps.Keys(testSupport))
	_, err = goFiles(roots, false, func(at string, file *ast.File, fileSet *token.FileSet) {
		for _, importPath := range supports {
			if strings.Contains(filepath.ToSlash(at), testSupport[importPath]) {
				return
			}
		}
		for _, importPath := range supports {
			if len(importNames(file, importPath)) > 0 {
				supportImporters = append(supportImporters, at)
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
	if err != nil {
		return nil, nil, err
	}
	return reads, supportImporters, nil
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

func TestEnvironmentReadsKeepsTestSupportBehindProductionImports(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, file, importPath string
	}{
		{"benchtime", "dispatch/benchtime/helper.go", "github.com/sjawhar/envoy/internal/dispatch/benchtime"},
		{"processestest", "dispatch/processes/processestest/helper.go", "github.com/sjawhar/envoy/internal/dispatch/processes/processestest"},
	} {
		t.Run(row.name, func(t *testing.T) {
			root := t.TempDir()
			plant := func(name, source string) {
				t.Helper()
				at := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(at), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(at, []byte(source), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			plant("dispatch/store/storetest/reader.go", `package storetest
import "os"
var databaseURL = os.Getenv("DISPATCH_TEST_DATABASE_URL")
`)
			plant(row.file, `package support
import _ "`+storetestImport+`"
`)
			reads, supportImporters, err := environmentReads(root)
			if err != nil {
				t.Fatal(err)
			}
			if len(reads) != 0 || len(supportImporters) != 0 {
				t.Errorf("test support alone: reads %q, support importers %q, want neither", reads, supportImporters)
			}

			plant("dispatch/production.go", `package dispatch
import (
	env "os"
	_ "`+row.importPath+`"
)
var setting = env.Getenv("UNLISTED_SETTING")
`)
			reads, supportImporters, err = environmentReads(root)
			if err != nil {
				t.Fatal(err)
			}
			caller := filepath.Join(root, "dispatch/production.go")
			if want := []string{filepath.ToSlash(caller) + " os.Getenv"}; !slices.Equal(reads, want) {
				t.Errorf("production reads: got %q, want %q", reads, want)
			}
			if want := []string{caller}; !slices.Equal(supportImporters, want) {
				t.Errorf("production support importers: got %q, want %q", supportImporters, want)
			}
		})
	}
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
