package textcheck

//ci:reads packages/envoy/cmd/dispatch/**/*.go !**/*_test.go !**/testdata/** TestNoReaderBypassesTheSettingsTable environmentReads walks the dispatch command
//ci:reads packages/envoy/internal/dispatch/**/*.go !**/*_test.go !**/testdata/** TestNoReaderBypassesTheSettingsTable environmentReads walks Dispatch's packages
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

// The packages under internal/dispatch that read the process environment for themselves, test
// support that only test files may import: storetestImport, the Postgres fixture of Dispatch's
// tests (DISPATCH_TEST_DATABASE_URL), and telemetrytestImport, the event store's servers and reader
// of the store's tests (telemetrytest.EnvOptions' TELEMETRY_* settings), whose reader subprocess
// inherits the test's environment.
const (
	storetestImport     = "github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	telemetrytestImport = "github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// testSupport is the tree of each such package, by its import path.
var testSupport = map[string]string{
	storetestImport:     "store/storetest/",
	telemetrytestImport: "telemetry/telemetrytest/",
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
		// import in turn (TestTheGuardFindsAStoretestImportOutsideTheFixtureTree).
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

// writeFile writes contents under a test directory and returns its path.
func writeFile(t *testing.T, name, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// settingsRow is one program of TestNoReaderBypassesTheSettingsTable: the roots its source is under
// and its one environment read, its settings table's. The test's Bazel data holds each row's roots.
type settingsRow struct {
	name           string
	roots, allowed []string
}

// settingsRows are the programs that read their environment in one place, over a settings table.
// Dispatch's is processSettings: `envoy-dispatch settings` and the generated configuration
// reference list the table's rows. The intake receiver's is its main's os.Environ, which it hands
// to its settings reader.
var settingsRows = []settingsRow{
	{"dispatch", []string{"../../cmd/dispatch", "../dispatch"}, []string{"../../cmd/dispatch/settings.go os.LookupEnv"}},
	{"receiver", []string{"../../cmd/intake-receiver", "../intake"}, []string{"../../cmd/intake-receiver/main.go os.Environ"}},
}

// settingsFaults is what TestNoReaderBypassesTheSettingsTable finds of a program whose source is
// under roots and whose one environment read is allowed: its environment reads when they are other
// than allowed, and its non-test files that import a test-support package (testSupport).
func settingsFaults(roots, allowed []string) ([]string, error) {
	reads, supportImporters, err := environmentReads(roots...)
	if err != nil {
		return nil, err
	}
	var faults []string
	if !slices.Equal(reads, allowed) {
		faults = append(faults, fmt.Sprintf("environment reads outside the settings table: %q, want only %q. Add the variable as a row of the program's settings table and hand its reader the value", reads, allowed))
	}
	if len(supportImporters) > 0 {
		faults = append(faults, fmt.Sprintf("non-test files import a test-support package (%s), which reads the environment outside the settings table: %q", strings.Join(slices.Sorted(maps.Keys(testSupport)), ", "), supportImporters))
	}
	return faults, nil
}

// Each program reads its environment at one entry point, before its settings table, and its
// packages receive validated values, never an environment reader of their own. A test-support
// package reads the environment for itself, so only test files import one.
func TestNoReaderBypassesTheSettingsTable(t *testing.T) {
	t.Parallel()
	for _, row := range settingsRows {
		t.Run(row.name, func(t *testing.T) {
			faults, err := settingsFaults(row.roots, row.allowed)
			if err != nil {
				t.Fatal(err)
			}
			for _, fault := range faults {
				t.Error(fault)
			}
		})
	}
}

// A row that leaves out its program's read site finds that read: the dispatch row with nothing
// allowed finds Dispatch's settings read, so a read no row allows fails the table.
func TestARowWithoutItsReadSiteFindsTheRead(t *testing.T) {
	t.Parallel()
	index := slices.IndexFunc(settingsRows, func(row settingsRow) bool { return row.name == "dispatch" })
	if index < 0 {
		t.Fatalf("the settings table %v has no dispatch row", settingsRows)
	}
	dispatch := settingsRows[index]
	faults, err := settingsFaults(dispatch.roots, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(faults) != 1 || !strings.Contains(faults[0], dispatch.allowed[0]) {
		t.Errorf("the dispatch row with no read site found %q, want one fault naming %s", faults, dispatch.allowed[0])
	}
}

// The guard sees a read however the file imports its package: under another name, or with no
// name at all, where the read is a bare Getenv.
func TestTheGuardSeesAReadUnderAnyImportName(t *testing.T) {
	t.Parallel()
	for name, probe := range map[string]string{
		"an aliased import":       "package auth\n\nimport environment \"os\"\n\nfunc acceptProbe() string { return environment.Getenv(\"DISPATCH_ACCEPT_PROBE\") }\n",
		"a dot import":            "package auth\n\nimport . \"os\"\n\nfunc acceptProbe() string { return Getenv(\"DISPATCH_ACCEPT_PROBE\") }\n",
		"a dot import of syscall": "package auth\n\nimport . \"syscall\"\n\nfunc acceptProbe() []string { return Environ() }\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := writeFile(t, filepath.Join("auth", "probe.go"), probe)
			reads, _, err := environmentReads(filepath.Dir(path))
			if err != nil {
				t.Fatal(err)
			}
			if len(reads) != 1 || !strings.HasPrefix(reads[0], filepath.ToSlash(path)+" ") {
				t.Errorf("environment reads %q, want the one in %s", reads, path)
			}
		})
	}
}

// The guard's storetest rule is that only test code imports the Postgres fixture: a test file, or a
// file of the fixture's own tree under store/storetest/, which is test support the guard already
// reads as fixture for its environment reads - a shared helper there, such as the lock-step
// prover (store/storetest/lockstep), is imported only by test files itself. A non-test file
// anywhere else that imports storetest is still found.
func TestTheGuardFindsAStoretestImportOutsideTheFixtureTree(t *testing.T) {
	t.Parallel()
	probe := "package probe\n\nimport _ \"" + storetestImport + "\"\n"
	for name, want := range map[string]bool{
		filepath.Join("auth", "probe.go"):                              true,
		filepath.Join("store", "storetest", "lockstep", "lockstep.go"): false,
	} {
		t.Run(filepath.ToSlash(name), func(t *testing.T) {
			path := writeFile(t, name, probe)
			_, importers, err := environmentReads(filepath.Dir(path))
			if err != nil {
				t.Fatal(err)
			}
			if found := slices.Contains(importers, path); found != want {
				t.Errorf("the guard found %s importing storetest: %t, want %t (it found %q)", path, found, want, importers)
			}
		})
	}
}
