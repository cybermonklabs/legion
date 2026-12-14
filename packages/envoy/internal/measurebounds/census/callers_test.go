package main

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// callerRow is one row of callerTable: a function that calls a
// request helper, and what it does when the helper answers that the connection lost the request.
type callerRow struct {
	// Package is the caller's package, its directory relative to the module root (internal/bus),
	// so that two packages' functions of one name never share a row.
	Package string
	// Function is the caller as census -callers prints it: Recv.Method or Func.
	Function string
	// Helper is the request helper it calls, as requestHelpers names it.
	Helper string
	// Calls is how many calls of Helper Function makes.
	Calls int
	// RecoversIn is the function, the caller itself or one above it, that acts on the loss.
	RecoversIn string
	// Kind is read, write-twice-safe, write or answers-loss.
	Kind string
	// OnLoss is sends-again, reads-back or answers-loss.
	OnLoss string
	// Holds is none, or what the caller holds from the call to RecoversIn.
	Holds string
	// Test is the test that holds the row, as <package directory>.<TestName>.
	Test string
	// Source is where the recovery comes from: main, #4278 or INFRA-8447.
	Source string
}

// callerKey is a group of calls: one function's calls of one helper.
type callerKey struct {
	Package, Function, Helper string
}

func TestEveryCallerOfTheRequestHelperHasItsRecovery(t *testing.T) {
	root := censusRoot(t)
	census, stderr, code := censusOf("-callers", root)
	if code != 0 {
		t.Fatalf("census -callers %s exited %d, want 0:\n%s\nits standard error:\n%s", root, code, census, stderr)
	}
	calls := map[callerKey][]string{}
	var unwatched []string
	for _, line := range strings.Split(strings.TrimSuffix(census, "\n"), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 4 && fields[0] == "LEFT" {
			// A call the route leaves alone (main.go's leftAlone): it has no row.
			t.Logf("%s", line)
			continue
		}
		if len(fields) == 4 && fields[0] == "UNWATCHED" {
			file, _, _ := strings.Cut(fields[1], ":")
			unwatched = append(unwatched, fmt.Sprintf("%s %s calls %s (%s), a method of nats.go's legacy JetStream context that no wrapper declares, so no watch ends its wait at the drop", filepath.ToSlash(filepath.Dir(filepath.FromSlash(file))), fields[2], fields[3], fields[1]))
			continue
		}
		if len(fields) != 4 || fields[0] != "CALL" {
			t.Fatalf("census -callers printed %q, which is no CALL <file>:<line> <function> <helper> line, no UNWATCHED line and no LEFT line", line)
		}
		file, _, _ := strings.Cut(fields[1], ":")
		key := callerKey{Package: filepath.ToSlash(filepath.Dir(filepath.FromSlash(file))), Function: fields[2], Helper: fields[3]}
		calls[key] = append(calls[key], fields[1])
	}
	if len(calls) == 0 {
		t.Fatalf("census -callers %s printed no call of a request helper, so it judged nothing", root)
	}

	problems := unwatched
	rows := map[callerKey]callerRow{}
	for _, row := range callerTable {
		key := callerKey{Package: row.Package, Function: row.Function, Helper: row.Helper}
		if _, ok := rows[key]; ok {
			problems = append(problems, fmt.Sprintf("callerTable has two rows for %s %s calling %s", row.Package, row.Function, row.Helper))
		}
		rows[key] = row
	}
	for key, sites := range calls {
		row, ok := rows[key]
		switch {
		case !ok:
			problems = append(problems, fmt.Sprintf("%s %s calls %s %d times (%s) and has no row in callerTable", key.Package, key.Function, key.Helper, len(sites), strings.Join(sites, ", ")))
		case row.Calls != len(sites):
			problems = append(problems, fmt.Sprintf("%s %s calls %s %d times (%s), and its row says %d", key.Package, key.Function, key.Helper, len(sites), strings.Join(sites, ", "), row.Calls))
		}
	}
	tests := map[string]map[string]bool{}
	for key, row := range rows {
		if _, ok := calls[key]; !ok {
			problems = append(problems, fmt.Sprintf("callerTable's row for %s %s calling %s matches no call", row.Package, row.Function, row.Helper))
		}
		dir, name, ok := cutLast(row.Test, ".")
		if !ok {
			problems = append(problems, fmt.Sprintf("callerTable's row for %s %s names its test %q, which is no <package directory>.<TestName>", row.Package, row.Function, row.Test))
		} else {
			if tests[dir] == nil {
				tests[dir] = testFunctions(t, filepath.Join(root, filepath.FromSlash(dir)))
			}
			if !tests[dir][name] {
				problems = append(problems, fmt.Sprintf("callerTable's row for %s %s names the test %s, and no _test.go file of %s declares func %s(", row.Package, row.Function, row.Test, dir, name))
			}
		}
		if row.Holds != "none" {
			problems = append(problems, fmt.Sprintf("callerTable's row for %s %s holds %q from the call to %s, where it must hold nothing", row.Package, row.Function, row.Holds, row.RecoversIn))
		}
	}
	slices.Sort(problems)
	for _, problem := range problems {
		t.Error(problem)
	}
}

// plantedUnwatched calls, on a legacy JetStream context, StreamInfo, which namedRequests declares,
// and DeleteMsg, which no wrapper declares, so its call reaches the method nats.go's context
// promotes and waits with no watch.
const plantedUnwatched = `package bus

import "github.com/nats-io/nats.go"

func censusControlUnwatched(js nats.JetStreamContext) error {
	if _, err := js.StreamInfo("S"); err != nil {
		return err
	}
	return js.DeleteMsg("S", 1)
}
`

// A call of a method of the legacy JetStream context that no wrapper declares prints UNWATCHED,
// and the call of a method one declares beside it prints the call of the wrappers it is.
func TestTheCallersCensusPrintsACallOfAMethodNoWrapperDeclaresAsUnwatched(t *testing.T) {
	root := censusRoot(t)
	tree := filepath.Join(t.TempDir(), filepath.Base(root))
	copyFiles(t, root, tree, moduleFiles(t, root))
	callers := func() []string {
		t.Helper()
		census, stderr, code := censusOf("-callers", tree)
		if code != 0 {
			t.Fatalf("census -callers %s exited %d, want 0:\n%s\nits standard error:\n%s", tree, code, census, stderr)
		}
		return strings.Split(strings.TrimSuffix(census, "\n"), "\n")
	}
	unplanted := callers()
	const file = "internal/bus/census_control_unwatched.go"
	planted := filepath.Join(tree, filepath.FromSlash(file))
	if _, err := os.Lstat(planted); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s is in the tree already, so the plant cannot be its own file", planted)
	}
	if err := os.WriteFile(planted, []byte(plantedUnwatched), 0o644); err != nil {
		t.Fatal(err)
	}
	added, removed := lineChanges(unplanted, callers())
	want := []string{
		"CALL " + file + ":6 censusControlUnwatched " + wrappersLabel,
		"UNWATCHED " + file + ":9 censusControlUnwatched nats.JetStreamManager.DeleteMsg",
	}
	if !slices.Equal(added, want) || len(removed) != 0 {
		t.Errorf("census -callers of the planted tree adds %q and drops %q of the unplanted tree's lines, want it to add %q and drop none", added, removed, want)
	}
}

// cutLast is s cut around the last sep.
func cutLast(s, sep string) (before, after string, found bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}

// testFunctions are the names of the functions the _test.go files of dir declare, receivers
// aside.
func testFunctions(t *testing.T, dir string) map[string]bool {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	fset := token.NewFileSet()
	for _, name := range files {
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			if decl, ok := decl.(*ast.FuncDecl); ok && decl.Recv == nil {
				names[decl.Name.Name] = true
			}
		}
	}
	return names
}
