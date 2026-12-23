package textcheck

//ci:reads packages/envoy/cmd/intake-receiver/*.go !**/*_test.go TestNoReaderBypassesTheSettingsTable environmentReads walks the receiver command
//ci:reads packages/envoy/internal/intake/**/*.go !**/*_test.go !**/testdata/** TestNoReaderBypassesTheSettingsTable environmentReads walks receiver packages
//ci:reads packages/envoy/cmd/catchup/*.go !**/*_test.go TestNoReaderBypassesTheSettingsTable environmentReads walks the catch-up command
//ci:reads packages/envoy/internal/catchup/**/*.go !**/*_test.go !**/testdata/** TestNoReaderBypassesTheSettingsTable environmentReads walks catch-up packages

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// The packages under internal/dispatch that read the process environment for themselves, test
// support that only test files may import: storetestImport, the Postgres fixture of Dispatch's
// tests (DISPATCH_TEST_DATABASE_URL); telemetrytestImport, the event store's servers and reader
// of the store's tests (telemetrytest.EnvOptions' TELEMETRY_* settings), whose reader subprocess
// inherits the test's environment; and xidwindowtestImport, the xid window rig
// (DISPATCH_XID_REQUIRE_GAP_JUDGMENT).
const (
	storetestImport     = "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	telemetrytestImport = "github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	xidwindowtestImport = "github.com/sjawhar/envoy/internal/dispatch/xidwindowtest"
)

// testSupport is the tree of each such package, by its import path.
var testSupport = map[string]string{
	storetestImport:     "store/storetest/",
	telemetrytestImport: "telemetry/telemetrytest/",
	xidwindowtestImport: "dispatch/xidwindowtest/",
}

// environmentReaders are the functions that read the process environment, by package.
var environmentReaders = map[string][]string{
	"os":      {"Getenv", "LookupEnv", "Environ", "ExpandEnv"},
	"syscall": {"Getenv", "Environ"},
}

// environmentReads reads the non-test Go files under roots (goFiles) and returns each reference to
// an environment reader as "<path> <package>.<name>", whatever name the file imports the package
// under, and each dot import of a reader's package as "<path> import . <package>": with the
// package's names unqualified, a read cannot be told from a call to the file's own function, so
// the import is the finding. It also returns the files that import a test-support package
// (testSupport).
func environmentReads(roots ...string) (reads, supportImporters []string, err error) {
	readers := slices.Sorted(maps.Keys(environmentReaders))
	supports := slices.Sorted(maps.Keys(testSupport))
	_, err = goFiles(roots, false, func(at string, file *ast.File, fileSet *token.FileSet) {
		// A file of a test-support package's own tree is test support: its environment reads are
		// the fixture's, and its import of the package is a shared helper's that only test files
		// import in turn.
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
		// The name each environment-reading package has in this file.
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

// goFiles parses each non-test Go file under roots, testdata and node_modules passed over, or with
// shallow each of the roots' own files and none below them, and hands each to each with its path
// and the file set it was parsed into. It counts the files it read. Every check of this package
// that reads Go source reads it through here.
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

// importNames is each name file imports importPath under: the path's last element where the import
// names none, as it is for each package these checks look for, the name it gives otherwise, and
// "." for a dot import.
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

// Each program reads its environment at one entry point before its settings table.
// Product packages receive validated values, never an unrestricted environment reader.
// Dispatch's processEnvironNames reads variable names, not their values, so config check can
// report names absent from the table.
func TestNoReaderBypassesTheSettingsTable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		roots, allowed []string
	}{
		{"dispatch", []string{"../../cmd/dispatch", "../dispatch"}, []string{"../../cmd/dispatch/settings.go os.LookupEnv", "../../cmd/dispatch/settings.go os.Environ"}},
		{"receiver", []string{"../../cmd/intake-receiver", "../intake"}, []string{"../../cmd/intake-receiver/main.go os.Environ"}},
		{"catchup", []string{"../../cmd/catchup", "../catchup"}, []string{"../../cmd/catchup/main.go os.Environ"}},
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
