package kvwatch_test

//ci:reads packages/envoy/**/*.go !packages/envoy/infra/** !packages/envoy/**/testdata/** TestEverySweepingReadKeepsTheWindowWrite calls sweepingReads on the module root (moduleRoot), whose walk passes over testdata, vendor, dot and underscore directories and infra, a directory holding a go.mod of its own, and parses every non-test .go file it finds and the _test.go files of each package directory windowWriteTests names

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// windowWriteTests names, for each sweeping read of the module (sweepingReads), the tests that
// write a row in its window and see the read keep it. A test is its package directory, from the
// module root, and its name (internal/session.TestX), or a case of it (internal/kvwatch.TestX/the
// case's name).
var windowWriteTests = map[string][]string{
	"cache session.sessionCache": {
		"internal/session.TestASessionRegisteredAsTheFirstReadStartsIsListedOnceTheReadCompletes",
		"internal/session.TestASessionAnotherListenerRegisteredAsTheFirstReadStartsIsListedOnceTheReadCompletes",
	},
	"cache session.knownCache": {
		"internal/session.TestAKnownSessionAnotherListenerStoredAsTheReadStartsIsHeldWholeOnceTheReadCompletes",
		"internal/session.TestAKnownSessionReplacedAfterTheKeyListIsHeldWholeFromTheLeader",
	},
	"cache store.interestCache": {
		"internal/store.TestAnInterestAnotherListenerStoredAsTheReadStartsIsHeldWholeOnceTheReadCompletes",
		"internal/store.TestAnInterestReplacedAfterTheKeyListIsHeldWholeFromTheLeader",
	},
	"cache store.roleCache": {
		"internal/store.TestARoleClaimAnotherListenerStoredAsTheReadStartsIsHeldOnceTheReadCompletes",
	},
	"cache cistore.ciCache": {
		"internal/cistore.TestACIRecordAnotherWriterStoredAsTheReadStartsIsHeldOnceTheReadCompletes",
	},
	"cache cistore.verifyCache": {
		"internal/cistore.TestAVerifyRequestStoredAsTheReadStartsIsListedOnceTheReadCompletes",
		"internal/kvwatch.TestAFilteredWatchsReadCompletesPastItsBarrier",
	},
	"cache main.taskCache": {
		"cmd/listener.TestATaskWrittenAsTheRelaysReadStartsIsStillRelayedOnceTheReadCompletes",
		"cmd/listener.TestATaskRelayUnderTheListenersGrantCompletesItsReadAndKeepsTheWindowWrite",
	},
	"copy sweep kvchunk.Chunks.CompleteRead: c.copy": {
		"internal/session.TestAKnownSessionAnotherListenerStoredAsTheReadStartsIsHeldWholeOnceTheReadCompletes",
		"internal/store.TestAnInterestAnotherListenerStoredAsTheReadStartsIsHeldWholeOnceTheReadCompletes",
		"internal/session.TestAKnownSessionReplacedAfterTheKeyListIsHeldWholeFromTheLeader",
		"internal/store.TestAnInterestReplacedAfterTheKeyListIsHeldWholeFromTheLeader",
		"internal/session.TestKnownSessionsUnmarkedNamesEachCopysOwnKeys",
		"internal/store.TestInterestsUnmarkedNamesEachCopysOwnKeys",
	},
	"copy sweep session.knownCache.CompleteRead: c.s.records": {
		"internal/session.TestAKnownSessionAnotherListenerStoredAsTheReadStartsIsHeldWholeOnceTheReadCompletes",
		"internal/session.TestAKnownSessionReplacedAfterTheKeyListIsHeldWholeFromTheLeader",
	},
	"copy sweep session.knownCache.CompleteRead: c.s.chunks": {
		"internal/session.TestAKnownSessionAnotherListenerStoredAsTheReadStartsIsHeldWholeOnceTheReadCompletes",
		"internal/session.TestAKnownSessionReplacedAfterTheKeyListIsHeldWholeFromTheLeader",
	},
	"copy sweep store.interestCache.CompleteRead: r.cache": {
		"internal/store.TestAnInterestAnotherListenerStoredAsTheReadStartsIsHeldWholeOnceTheReadCompletes",
		"internal/store.TestAnInterestReplacedAfterTheKeyListIsHeldWholeFromTheLeader",
	},
	"copy sweep store.interestCache.CompleteRead: r.chunks": {
		"internal/store.TestAnInterestAnotherListenerStoredAsTheReadStartsIsHeldWholeOnceTheReadCompletes",
		"internal/store.TestAnInterestReplacedAfterTheKeyListIsHeldWholeFromTheLeader",
	},
	"copy sweep store.roleClaimRepair.sweep: holders": {
		"internal/store.TestARoleClaimAnotherListenerStoredAsTheReadStartsIsHeldOnceTheReadCompletes",
	},
	"copy sweep session.sessionCache.CompleteRead: r.cache": {
		"internal/session.TestASessionRegisteredAsTheFirstReadStartsIsListedOnceTheReadCompletes",
		"internal/session.TestASessionAnotherListenerRegisteredAsTheFirstReadStartsIsListedOnceTheReadCompletes",
	},
	"copy sweep cistore.ciCache.CompleteRead: s.cache": {
		"internal/cistore.TestACIRecordAnotherWriterStoredAsTheReadStartsIsHeldOnceTheReadCompletes",
	},
	"copy sweep cistore.verifyCache.CompleteRead: c.v.requests": {
		"internal/cistore.TestAVerifyRequestStoredAsTheReadStartsIsListedOnceTheReadCompletes",
	},
	"read start Start": {
		"internal/kvwatch.TestAReadKeepsAWriteThatLandedAfterItsConsumerWasMade/the first read",
	},
	"read start Rewatch": {
		"internal/kvwatch.TestAReadKeepsAWriteThatLandedAfterItsConsumerWasMade/a reconnect's read",
	},
	"read start reread": {
		"internal/kvwatch.TestAReadKeepsAWriteThatLandedAfterItsConsumerWasMade/a resync",
	},
	"read end finishSettle": {
		"internal/kvwatch.TestAReadKeepsAWriteThatLandedAfterItsConsumerWasMade",
		"internal/kvwatch.TestARecreatedReadKeepsAWriteThroughAHandleCapturedBeforeIt",
		"internal/kvwatch.TestAReadAfterAStaleWatchWasDiscardedKeepsItsWindowWrite",
		"internal/kvwatch.TestTwoRecreationsInARowKeepTheLaterBucketsWindowWrite",
		"internal/kvwatch.TestAWatcherThatMayNotWriteSettlesWithNoBarrier",
		"cmd/listener.TestATaskRelayUnderTheListenersGrantCompletesItsReadAndKeepsTheWindowWrite",
	},
	"read end settleFailed": {
		"internal/kvwatch.TestAReadWhoseBarrierCannotBeWrittenRemovesNothing",
	},
}

// Every read path of kvwatch that sweeps rows the read did not see keeps a row written in the
// read's window: a row stored after the watch made its consumer and before the read started
// is one the read keeps, so the sweep at its completion never removes it. The paths are found in
// the module's source, not listed by hand (sweepingReads): each cache, whose CompleteRead a read's
// completion calls; each copy sweep, a call of a copy's CompleteRead outside kvwatch; and each of
// kvwatch's own functions that starts a read (it calls watch) or ends one (it calls
// completeRead). The test fails for each member windowWriteTests has no row for, each row that
// names no member, and each test a row names that no test file of its package declares. A new
// member needs its own window-write test and its row in windowWriteTests; a member that goes takes
// its row with it.
func TestEverySweepingReadKeepsTheWindowWrite(t *testing.T) {
	inventory, err := sweepingReads(moduleRoot(t), tableDirs(windowWriteTests))
	if err != nil {
		t.Fatal(err)
	}
	for _, failure := range sweepingFailures(inventory.members, windowWriteTests, inventory.tests) {
		t.Error(failure)
	}
}

// The inventory and its comparison find what they guard: over testdata/sweeping, a tree holding one
// cache, one copy sweep, one read start and one read end beside a CompleteRead, a call of a copy's
// sweep and an interface that are none of them, a table that lacks the read end, names a member
// that is not there and names a test no test file declares fails exactly those three times, and a
// case of a declared test is found among its file's string literals.
func TestTheSweepingReadInventoryNamesWhatItsTableLacks(t *testing.T) {
	table := map[string][]string{
		"cache store.cache": {"store.TestACacheKeepsTheWindowWrite"},
		"copy sweep store.cache.CompleteRead: c.copy": {
			"store.TestACacheKeepsTheWindowWrite/a write in the read's window",
			"store.TestACopyKeepsTheWindowWrite",
		},
		"read start Start":      {"store.TestACacheKeepsTheWindowWrite"},
		"read end finishSettle": {"store.TestACacheKeepsTheWindowWrite"},
	}
	inventory, err := sweepingReads(filepath.Join("testdata", "sweeping"), tableDirs(table))
	if err != nil {
		t.Fatal(err)
	}
	got := sweepingFailures(inventory.members, table, inventory.tests)
	want := []string{
		"copy sweep store.cache.CompleteRead: c.copy: store.TestACopyKeepsTheWindowWrite is declared by no _test.go file of store",
		"no window-write test for member read end endScan",
		"table names read end finishSettle, which is no member",
	}
	if !slices.Equal(got, want) {
		t.Errorf("the comparison over testdata/sweeping failed with\n\t%s\nwant\n\t%s\n(its members: %s)",
			strings.Join(got, "\n\t"), strings.Join(want, "\n\t"), strings.Join(inventory.members, "; "))
	}
}

// sweepingInventory is what sweepingReads finds under a root: its sweeping reads, sorted, and, by
// package directory from the root, what that directory's _test.go files declare, for each
// directory sweepingReads was asked to read the tests of.
type sweepingInventory struct {
	members []string
	tests   map[string]declaredTests
}

// tableDirs is the package directories table's tests are in: the part of each entry before its
// first ".Test" (sweepingFailures). An entry that names no test names no directory, and
// sweepingFailures reports it.
func tableDirs(table map[string][]string) map[string]bool {
	dirs := map[string]bool{}
	for _, entries := range table {
		for _, entry := range entries {
			if at := strings.Index(entry, ".Test"); at >= 0 {
				dirs[entry[:at]] = true
			}
		}
	}
	return dirs
}

// declaredTests is what one package directory's _test.go files hold: the names of the top-level
// Test functions they declare, and the value of every string literal in them, among which the
// names of a test's cases are.
type declaredTests struct {
	funcs    map[string]bool
	literals map[string]bool
}

// sweepingReads parses every non-test Go file under root, without type checking, and names the
// sweeping reads they hold, each as one key:
//
//   - "cache P.T": a method CompleteRead of T, in package P, taking one kvwatch.Read (Read inside
//     kvwatch), which a read's completion calls (kvwatch.Cache);
//   - "copy sweep P.T.M: X", or "copy sweep P.F: X": a call X.CompleteRead() outside kvwatch, in
//     method M of T or in function F, which sweeps the copy X (kvwatch.Copy.CompleteRead);
//   - "read start F": a function of kvwatch that calls watch, which starts a read;
//   - "read end F": a function of kvwatch that calls completeRead, which ends one.
//
// It parses the _test.go files of testDirs alone, the package directories from root whose tests
// a table names (tableDirs), and notes what they declare; it parses no other test file.
//
// The walk passes over testdata, vendor and every directory whose name starts with a dot or an
// underscore, as go build does, and every directory below root that holds a go.mod, a module of its
// own (infra).
func sweepingReads(root string, testDirs map[string]bool) (sweepingInventory, error) {
	inventory := sweepingInventory{tests: map[string]declaredTests{}}
	members := map[string]bool{}
	files := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if path == root {
				return nil
			}
			if name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				return filepath.SkipDir
			}
			if _, err := os.Stat(filepath.Join(path, "go.mod")); err == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, ".go") {
			return nil
		}
		isTest := strings.HasSuffix(name, "_test.go")
		var dir string
		if isTest {
			rel, err := filepath.Rel(root, filepath.Dir(path))
			if err != nil {
				return err
			}
			if dir = filepath.ToSlash(rel); !testDirs[dir] {
				return nil
			}
		}
		file, err := parser.ParseFile(files, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		if !isTest {
			found, err := sweepingMembers(files, file)
			if err != nil {
				return fmt.Errorf("%s: %w", path, err)
			}
			for _, member := range found {
				members[member] = true
			}
			return nil
		}
		if err := inventory.note(dir, file); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		return nil
	})
	if err != nil {
		return sweepingInventory{}, fmt.Errorf("read the Go files under %s: %w", root, err)
	}
	inventory.members = slices.Sorted(maps.Keys(members))
	return inventory, nil
}

// note adds to dir's declarations the top-level Test functions and the string literals of file, a
// _test.go file of dir.
func (inventory sweepingInventory) note(dir string, file *ast.File) error {
	declared, ok := inventory.tests[dir]
	if !ok {
		declared = declaredTests{funcs: map[string]bool{}, literals: map[string]bool{}}
		inventory.tests[dir] = declared
	}
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Recv == nil && strings.HasPrefix(fn.Name.Name, "Test") {
			declared.funcs[fn.Name.Name] = true
		}
	}
	var err error
	ast.Inspect(file, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if !ok || literal.Kind != token.STRING || err != nil {
			return err == nil
		}
		var value string
		if value, err = strconv.Unquote(literal.Value); err == nil {
			declared.literals[value] = true
		}
		return err == nil
	})
	return err
}

// sweepingMembers names the sweeping reads file, a non-test file, declares (sweepingReads). A call
// in a function literal belongs to the declaration that holds it, and one in a package-level
// variable's value is named by that variable.
func sweepingMembers(files *token.FileSet, file *ast.File) ([]string, error) {
	pkg := file.Name.Name
	var members []string
	for _, decl := range file.Decls {
		switch decl := decl.(type) {
		case *ast.FuncDecl:
			owner := decl.Name.Name
			if receiver := receiverType(decl); receiver != "" {
				owner = receiver + "." + owner
				if decl.Name.Name == "CompleteRead" && takesOneRead(decl.Type.Params, pkg) {
					members = append(members, "cache "+pkg+"."+receiver)
				}
			}
			if decl.Body == nil {
				continue
			}
			found, err := callMembers(files, pkg, decl.Name.Name, owner, decl.Body)
			if err != nil {
				return nil, err
			}
			members = append(members, found...)
		case *ast.GenDecl:
			for _, spec := range decl.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok {
					continue
				}
				var names []string
				for _, name := range value.Names {
					names = append(names, name.Name)
				}
				owner := strings.Join(names, ", ")
				found, err := callMembers(files, pkg, owner, owner, value)
				if err != nil {
					return nil, err
				}
				members = append(members, found...)
			}
		}
	}
	return members, nil
}

// callMembers names the sweeping reads the calls under body make. body is what declaration name
// of package pkg holds, and owner is that name, with its receiver type before it for a method.
func callMembers(files *token.FileSet, pkg, name, owner string, body ast.Node) ([]string, error) {
	var members []string
	var err error
	ast.Inspect(body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok || err != nil {
			return err == nil
		}
		switch fun := call.Fun.(type) {
		case *ast.SelectorExpr:
			_, onIdent := fun.X.(*ast.Ident)
			switch {
			case pkg != "kvwatch" && fun.Sel.Name == "CompleteRead" && len(call.Args) == 0:
				var copied strings.Builder
				if err = printer.Fprint(&copied, files, fun.X); err == nil {
					members = append(members, "copy sweep "+pkg+"."+owner+": "+copied.String())
				}
			case pkg == "kvwatch" && onIdent && fun.Sel.Name == "watch":
				members = append(members, "read start "+name)
			case pkg == "kvwatch" && onIdent && fun.Sel.Name == "completeRead":
				members = append(members, "read end "+name)
			}
		case *ast.Ident:
			if pkg == "kvwatch" && fun.Name == "completeRead" {
				members = append(members, "read end "+name)
			}
		}
		return err == nil
	})
	return members, err
}

// receiverType is the name of method's receiver type, its pointer and type parameters stripped,
// or "" for a plain function.
func receiverType(method *ast.FuncDecl) string {
	if method.Recv == nil || len(method.Recv.List) == 0 {
		return ""
	}
	receiver := method.Recv.List[0].Type
	if pointer, ok := receiver.(*ast.StarExpr); ok {
		receiver = pointer.X
	}
	switch generic := receiver.(type) {
	case *ast.IndexExpr:
		receiver = generic.X
	case *ast.IndexListExpr:
		receiver = generic.X
	}
	if named, ok := receiver.(*ast.Ident); ok {
		return named.Name
	}
	return ""
}

// takesOneRead reports whether params, those of a function of package pkg, are exactly one
// kvwatch.Read: the selector outside kvwatch, and the bare Read inside it.
func takesOneRead(params *ast.FieldList, pkg string) bool {
	if params == nil || len(params.List) != 1 || len(params.List[0].Names) > 1 {
		return false
	}
	switch read := params.List[0].Type.(type) {
	case *ast.SelectorExpr:
		named, ok := read.X.(*ast.Ident)
		return ok && named.Name == "kvwatch" && read.Sel.Name == "Read"
	case *ast.Ident:
		return pkg == "kvwatch" && read.Name == "Read"
	}
	return false
}

// sweepingFailures compares members, the sweeping reads sweepingReads found, with table, which
// names each member's window-write tests, and returns, sorted, one failure for each member the
// table names no test for, each table entry that is no member, and each test an entry names that
// no _test.go file of its package directory declares (tests): a test is
// <directory>.<TestName>, split at the first ".Test", or <directory>.<TestName>/<case>, whose case
// must also be the value of a string literal of one of those files.
func sweepingFailures(members []string, table map[string][]string, tests map[string]declaredTests) []string {
	var failures []string
	for _, member := range members {
		if len(table[member]) == 0 {
			failures = append(failures, "no window-write test for member "+member)
		}
	}
	for key, entries := range table {
		if !slices.Contains(members, key) {
			failures = append(failures, "table names "+key+", which is no member")
		}
		for _, entry := range entries {
			at := strings.Index(entry, ".Test")
			if at < 0 {
				failures = append(failures, key+": "+entry+" names no test: write it as <directory>.<TestName> or <directory>.<TestName>/<case>")
				continue
			}
			dir := entry[:at]
			test, testCase, isCase := strings.Cut(entry[at+1:], "/")
			declared := tests[dir]
			if !declared.funcs[test] || (isCase && !declared.literals[testCase]) {
				failures = append(failures, key+": "+entry+" is declared by no _test.go file of "+dir)
			}
		}
	}
	slices.Sort(failures)
	return failures
}

// moduleRoot is the root of the module the test runs in: the first directory, from the working
// directory up, that holds a go.mod.
func moduleRoot(t *testing.T) string {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for dir := wd; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		if filepath.Dir(dir) == dir {
			t.Fatalf("no directory from %s up holds a go.mod", wd)
		}
	}
}
