package graphstore

import (
	"bytes"
	"errors"
	"fmt"
	"go/ast"
	"go/build"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore/graphstoretest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/lockstep"
)

// moduleRoot is the packages/envoy module, read from this package's own directory.
const moduleRoot = "../../.."

// graphstoreImportPath is the path a file outside this package names the store by.
const graphstoreImportPath = "github.com/sjawhar/envoy/internal/dispatch/graphstore"

// graphstoreDirectory is this package's own directory under moduleRoot, where its writers are
// named without a package.
const graphstoreDirectory = "internal/dispatch/graphstore"

// graphseedtestDirectory is the one package besides the store's own whose statements write its
// tables: graphseedtest, which seeds for other packages' tests the rows the store's writers
// refuse to write, and which no deployment builds. Any other package under the store's directory
// is held to the rule like every package outside it.
const graphseedtestDirectory = graphstoreDirectory + "/graphseedtest"

// storeWriteFunctions are the calls a write of graph_nodes and graph_tuples from outside this
// package goes through (graphstoretest.WriteFunctions), the same ones docs' register of the
// tree's passes scans for (storeWriterCall), and the session writers beside them, held in
// graphstoretest so api's scan of the projections' writers reads the same list. A write that
// holds a statement of its own instead is found by rawStoreWrite, and none outside this package
// may hold one.
var storeWriteFunctions = graphstoretest.WriteFunctions()

// rawStoreWrite matches a statement that writes graph_nodes or graph_tuples itself rather than
// through one of storeWriteFunctions: an insert, an update or a delete, in any case, over any
// whitespace, and under the schema's name as well as bare.
var rawStoreWrite = regexp.MustCompile(`(?is)\b(?:insert\s+into|update|delete\s+from)\s+(?:public\s*\.\s*)?graph_(?:nodes|tuples)\b`)

// storeWriteCallSites is every function outside the tests that calls one of storeWriteFunctions,
// each beside the test that drives its lock steps, as the register of the store's writers holds
// them (lockstep.StoreWriteCallSites). The register is held there rather than here so that
// graphcensus's TestTheSizingCountsEveryTupleTheWritersAppend, which drives every site it lists,
// reads the one list this test holds to the module's source.
var storeWriteCallSites = lockstep.StoreWriteCallSites()

// TestEveryStoreWriteCallSiteIsListed reads the module's source, every Go file but the tests,
// and finds each function that names one of storeWriteFunctions, called or passed on as a value,
// and each function outside this package whose string literals hold a statement writing
// graph_nodes or graph_tuples (rawStoreWrite). It fails on a site storeWriteCallSites does not
// list, naming the site and the call, so a new writer of the store cannot appear without its lock
// steps being proven, and on a listed site the source no longer holds, so the list never names a
// writer that is gone. It fails on every statement outside this package that writes the store,
// naming the site and the statement: this package is the one place that writes those tables, so
// such a statement moves behind a writer here. It parses the source rather than matching its
// text, so a call written over two lines, a comment that names a writer or spells a statement,
// and a method of another type that shares a writer's name are each read for what they are.
//
// It then reads the driver storeWriteCallSites names beside each site, and fails on a site that
// names none, and on one whose driver names a test no _test.go file of its package declares, read
// from those files as `go test` builds them with no build tag (requireALockStepDriver): either is
// a listed site whose lock steps no test of c-lock-order's run drives.
func TestEveryStoreWriteCallSiteIsListed(t *testing.T) {
	// The walk names the module's Go files, which are then read and parsed at once
	// (readForStoreWrites), each kept at its place in the walk and taken in that order after, so
	// the sites, the order of their calls and the first failure read as they do when one file is
	// read after another.
	var paths []string
	walked := filepath.WalkDir(moduleRoot, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			if path != moduleRoot && skippedDirectory(path, entry.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".go") && !strings.HasSuffix(path, "_test.go") {
			paths = append(paths, path)
		}
		return nil
	})
	reads := make([]storeWriteRead, len(paths))
	inParallel(len(paths), func(index int) {
		reads[index] = readForStoreWrites(paths[index])
	})
	found, raw := map[string][]string{}, map[string][]string{}
	parsed := 0
	for _, read := range reads {
		if read.err != nil {
			t.Fatal(read.err)
		}
		if !read.parsed {
			continue
		}
		parsed++
		for site, calls := range read.sites {
			found[site] = append(found[site], calls...)
		}
		for site, statements := range read.raw {
			raw[site] = append(raw[site], statements...)
		}
	}
	if walked != nil {
		t.Fatalf("read the module's source under %s: %v", moduleRoot, walked)
	}
	if parsed == 0 || len(found) == 0 {
		t.Fatalf("read %d files naming graphstore or its tables and found %d store writers: the walk read nothing worth checking", parsed, len(found))
	}
	t.Logf("read %d files naming graphstore or its tables under %s and found %d store writer sites", parsed, moduleRoot, len(found))

	sites := make([]string, 0, len(found))
	for site := range found {
		sites = append(sites, site)
	}
	slices.Sort(sites)
	for _, site := range sites {
		t.Logf("store writer %s (%s), its lock steps driven by %s", site, strings.Join(found[site], ", "), storeWriteCallSites[site])
		if _, listed := storeWriteCallSites[site]; !listed {
			t.Errorf("%s writes the store (%s) and is not in storeWriteCallSites: a new writer of graph_nodes and graph_tuples takes the lock order written on api/inbox_read.go's markInboxReadThreads, so a test of its own package drives its steps and then it is listed here beside that test",
				site, strings.Join(found[site], ", "))
		}
	}
	tests := map[string]map[string]bool{}
	for _, site := range slices.Sorted(maps.Keys(storeWriteCallSites)) {
		if _, ok := found[site]; !ok {
			t.Errorf("storeWriteCallSites lists %s, and no file of the module holds a call of a store writer or a statement writing the store there any more: take it off the list, since the proofs of the writers rest on it naming the ones there are", site)
		}
		requireALockStepDriver(t, site, storeWriteCallSites[site], tests)
	}
	for _, site := range slices.Sorted(maps.Keys(raw)) {
		t.Errorf("%s writes the store with a statement of its own (%s): graphstore is the one place that writes graph_nodes and graph_tuples, so the statement moves behind one of its writers (storeWriteFunctions) and the site calls that writer",
			site, strings.Join(raw[site], ", "))
	}
}

// storeWriteRead is what one Go file of the module holds for TestEveryStoreWriteCallSiteIsListed:
// whether it names graphstore or its tables, and so was parsed, the sites it names a store writer
// at (storeWriteSitesIn), the sites it writes the store at with a statement of its own
// (rawStoreWritesIn), and the error that ended its read, if one did.
type storeWriteRead struct {
	parsed bool
	sites  map[string][]string
	raw    map[string][]string
	err    error
}

// readForStoreWrites reads one Go file of the module at path, as storeWriteRead says. It calls no
// method of a test's t, so it runs on any goroutine.
func readForStoreWrites(path string) storeWriteRead {
	source, err := os.ReadFile(path)
	if err != nil {
		return storeWriteRead{err: fmt.Errorf("read the module's source under %s: %w", moduleRoot, err)}
	}
	// A file that names the store names it by its import path or is the store's own package,
	// and both spell the word; a file that writes the store's tables itself spells one of their
	// names, in whatever case its statement is written in (spellsAStoreTable). The rest of the
	// module is never parsed.
	if !bytes.Contains(source, []byte("graphstore")) && !spellsAStoreTable(source) {
		return storeWriteRead{}
	}
	relative, err := repositoryPath(moduleRoot, path)
	if err != nil {
		return storeWriteRead{err: fmt.Errorf("read the module's source under %s: %w", moduleRoot, err)}
	}
	files := token.NewFileSet()
	file, err := parser.ParseFile(files, relative, source, parser.SkipObjectResolution)
	if err != nil {
		return storeWriteRead{err: fmt.Errorf("parse %s: %w", relative, err)}
	}
	return storeWriteRead{parsed: true, sites: storeWriteSitesIn(relative, files, file), raw: rawStoreWritesIn(relative, files, file)}
}

// spellsAStoreTable is whether source spells graph_nodes or graph_tuples, each of its letters in
// either case. That is what bytes.Contains answers of bytes.ToLower(source) and each name, with
// no lowered copy of the file: of the runes past ASCII, only İ and K lower to an ASCII letter, i
// and k, which neither name holds, so a name in the lowered text is a run of ASCII bytes that
// source holds in some case. Both names hold their one byte with no case, the underscore, at the
// same place, so the search looks for them only round each underscore.
func spellsAStoreTable(source []byte) bool {
	const before = len("graph")
	for at := 0; ; at++ {
		next := bytes.IndexByte(source[at:], '_')
		if next < 0 {
			return false
		}
		at += next
		if at >= before && (hasPrefixFold(source[at-before:], "graph_nodes") || hasPrefixFold(source[at-before:], "graph_tuples")) {
			return true
		}
	}
}

// hasPrefixFold is whether text starts with word, which is written in lower-case ASCII, each of
// its letters in either case.
func hasPrefixFold(text []byte, word string) bool {
	return len(text) >= len(word) && bytes.EqualFold(text[:len(word)], []byte(word))
}

// lockStepDriver is a driver as storeWriteCallSites names one: a package's directory, a '#', and
// the name of a test.
var lockStepDriver = regexp.MustCompile(`^([a-z0-9][a-z0-9_./-]*)#(Test\w*)$`)

// requireALockStepDriver fails unless driver, the test storeWriteCallSites names beside site, is a
// test the package it names declares in a _test.go file `go test` builds with no build tag, which
// is how c-lock-order's run builds it. A site with no driver, or with one that names a test no such
// file declares, is a site whose lock steps the run drives no test of. tests holds each package's
// tests by the directory a driver names, read once.
func requireALockStepDriver(t *testing.T, site, driver string, tests map[string]map[string]bool) {
	t.Helper()
	match := lockStepDriver.FindStringSubmatch(driver)
	if match == nil {
		t.Errorf("storeWriteCallSites names %q beside %s, which is no test that drives its lock steps: name one as \"<package dir>#<TestName>\", the package's directory named as a site's file is (from internal/dispatch where it lives under it), and a test of that package that runs %s and holds each of its steps in another transaction to read where it waits",
			driver, site, site)
		return
	}
	directory, name := match[1], match[2]
	declared, read := tests[directory]
	if !read {
		declared = testsDeclaredIn(t, directory)
		tests[directory] = declared
	}
	if !declared[name] {
		// The directory as the module names it, which is how a reader finds the package.
		shown, err := filepath.Rel(moduleRoot, driverDirectory(directory))
		if err != nil {
			shown = driverDirectory(directory)
		}
		t.Errorf("storeWriteCallSites names %s as the test that drives the lock steps of %s, and no _test.go file of %s that `go test` builds declares func %s(*testing.T): c-lock-order's run drives no test of %s until one does",
			driver, site, filepath.ToSlash(shown), name, site)
	}
}

// testsDeclaredIn is every test the package in directory declares, by name, read from the
// _test.go files `go test` builds for it with no build tag (build.Default), so a test that only a
// tagged build compiles is none. A directory that is not there declares none. The files are read
// at once (testsDeclaredBy), and taken in the order of the directory after, so a failure names
// the first file that fails, as a read of one file after another does.
func testsDeclaredIn(t *testing.T, directory string) map[string]bool {
	t.Helper()
	path := driverDirectory(directory)
	declared := map[string]bool{}
	entries, err := os.ReadDir(path)
	if errors.Is(err, fs.ErrNotExist) {
		return declared
	}
	if err != nil {
		t.Fatalf("read the test files of %s: %v", path, err)
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), "_test.go") {
			names = append(names, entry.Name())
		}
	}
	tests := make([][]string, len(names))
	failures := make([]error, len(names))
	inParallel(len(names), func(index int) {
		tests[index], failures[index] = testsDeclaredBy(path, names[index])
	})
	for index := range names {
		if failures[index] != nil {
			t.Fatal(failures[index])
		}
		for _, test := range tests[index] {
			declared[test] = true
		}
	}
	return declared
}

// testsDeclaredBy is every test the _test.go file name of the package in path declares, and none
// when a build with no tag leaves the file out. It calls no method of a test's t, so it runs on
// any goroutine.
func testsDeclaredBy(path, name string) ([]string, error) {
	built, err := build.Default.MatchFile(path, name)
	if err != nil {
		return nil, fmt.Errorf("read the build constraints of %s: %w", filepath.Join(path, name), err)
	}
	if !built {
		return nil, nil
	}
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(path, name), nil, parser.SkipObjectResolution)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", filepath.Join(path, name), err)
	}
	var tests []string
	for _, declaration := range file.Decls {
		if function, ok := declaration.(*ast.FuncDecl); ok && isTestFunction(function) {
			tests = append(tests, function.Name.Name)
		}
	}
	return tests, nil
}

// isTestFunction is whether function is one `go test` runs as a test: a function, not a method,
// whose one parameter is a *testing.T and which answers nothing.
func isTestFunction(function *ast.FuncDecl) bool {
	if function.Recv != nil || function.Type.Results != nil {
		return false
	}
	parameters := function.Type.Params.List
	if len(parameters) != 1 || len(parameters[0].Names) > 1 {
		return false
	}
	pointer, ok := parameters[0].Type.(*ast.StarExpr)
	if !ok {
		return false
	}
	named, ok := pointer.X.(*ast.SelectorExpr)
	if !ok {
		return false
	}
	qualifier, ok := named.X.(*ast.Ident)
	return ok && qualifier.Name == "testing" && named.Sel.Name == "T"
}

// driverDirectory is the directory a driver names, read as siteKey writes a site's file: under
// internal/dispatch where such a directory is, and from the module otherwise.
func driverDirectory(directory string) string {
	under := filepath.Join(moduleRoot, "internal", "dispatch", filepath.FromSlash(directory))
	if info, err := os.Stat(under); err == nil && info.IsDir() {
		return under
	}
	return filepath.Join(moduleRoot, filepath.FromSlash(directory))
}

// skippedDirectory is a directory the walk does not enter: one Go itself ignores (testdata, a
// name starting with a dot or an underscore), a vendored or installed tree, and another module.
func skippedDirectory(path, name string) bool {
	if name == "testdata" || name == "vendor" || name == "node_modules" ||
		strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
		return true
	}
	_, err := os.Stat(filepath.Join(path, "go.mod"))
	return err == nil
}

// storeWriteSitesIn is every site one file names a store writer at, each with the calls it makes
// as "graphstore.<writer> at <file>:<line>". In the store's own package the writers are named
// bare; anywhere else through the name the file imports graphstore under.
func storeWriteSitesIn(relative string, files *token.FileSet, file *ast.File) map[string][]string {
	bare := filepath.ToSlash(filepath.Dir(relative)) == graphstoreDirectory && file.Name.Name == "graphstore"
	qualifier := ""
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil || path != graphstoreImportPath {
			continue
		}
		switch {
		case spec.Name == nil:
			qualifier = "graphstore"
		case spec.Name.Name == ".":
			bare = true
		case spec.Name.Name != "_":
			qualifier = spec.Name.Name
		}
	}
	if !bare && qualifier == "" {
		return nil
	}

	sites := map[string][]string{}
	for _, declaration := range file.Decls {
		site := siteKey(relative, "package-level declaration")
		var body ast.Node = declaration
		if decl, ok := declaration.(*ast.FuncDecl); ok {
			site = siteKey(relative, decl.Name.Name)
			if decl.Body == nil {
				continue
			}
			body = decl.Body
		}
		record := func(name *ast.Ident) {
			line := files.Position(name.Pos()).Line
			sites[site] = append(sites[site], "graphstore."+name.Name+" at "+relative+":"+strconv.Itoa(line))
		}
		var visit func(node ast.Node) bool
		visit = func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.SelectorExpr:
				if x, ok := node.X.(*ast.Ident); ok && qualifier != "" && x.Name == qualifier &&
					slices.Contains(storeWriteFunctions, node.Sel.Name) {
					record(node.Sel)
					return false
				}
				// The name after a dot is a field or a method of something else, never the
				// store's own function, so only the expression before it is read on.
				ast.Inspect(node.X, visit)
				return false
			case *ast.Ident:
				// Bare, a writer is named only in the store's own package or in a file that
				// dot-imports it.
				if bare && slices.Contains(storeWriteFunctions, node.Name) {
					record(node)
				}
			}
			return true
		}
		ast.Inspect(body, visit)
	}
	return sites
}

// rawStoreWritesIn is every site one file writes the store at with a statement of its own, each
// with the statements it holds as "<statement> at <file>:<line>", read from the file's string
// literals alone, so a statement a comment spells is none. The store's own package writes its
// tables that way by design, through the writers storeWriteFunctions names, and graphseedtest
// seeds what those writers refuse (graphseedtestDirectory), so the files of those two packages
// alone are not read here.
func rawStoreWritesIn(relative string, files *token.FileSet, file *ast.File) map[string][]string {
	if directory := filepath.ToSlash(filepath.Dir(relative)); directory == graphstoreDirectory || directory == graphseedtestDirectory {
		return nil
	}
	sites := map[string][]string{}
	for _, declaration := range file.Decls {
		site := siteKey(relative, "package-level declaration")
		if decl, ok := declaration.(*ast.FuncDecl); ok {
			site = siteKey(relative, decl.Name.Name)
		}
		ast.Inspect(declaration, func(node ast.Node) bool {
			literal, ok := node.(*ast.BasicLit)
			if !ok || literal.Kind != token.STRING {
				return true
			}
			text, err := strconv.Unquote(literal.Value)
			if err != nil {
				return true
			}
			for _, match := range rawStoreWrite.FindAllStringIndex(text, -1) {
				// A raw string holds its lines as the source does, so a statement inside one is
				// on the literal's line plus the line breaks before it.
				line := files.Position(literal.Pos()).Line
				if strings.HasPrefix(literal.Value, "`") {
					line += strings.Count(text[:match[0]], "\n")
				}
				statement := strings.ToLower(strings.Join(strings.Fields(text[match[0]:match[1]]), " "))
				sites[site] = append(sites[site], statement+" at "+relative+":"+strconv.Itoa(line))
			}
			return true
		})
	}
	return sites
}

// siteKey names a site as docs' register of the tree's passes names one (passKey): the file,
// from internal/dispatch where it lives under it and from the module otherwise, and the function.
func siteKey(relative, function string) string {
	return strings.TrimPrefix(relative, "internal/dispatch/") + "#" + function
}

// Reasoning, state and run-only sites are partitioned between these drivers and
// priorLockPlanSites, whose sites take a prior node row lock. The conversion calls
// existing writers, so it adds no key. Behavioral rows live in ./integration to
// keep api/refs initialization out of this package's closed-registry binary.
var reasoningStateAndRunPlanDrivers = map[string]string{
	"api/reasoning_write.go#writeReasoningNodes":    "api#TestEveryApiStoreWriterTakesTheStoreLockOrder",
	"api/reasoning_write.go#writeReasoningPointer":  "api#TestEveryApiStoreWriterTakesTheStoreLockOrder",
	"api/reasoning_write.go#writeNodeState":         "api#TestEveryApiStoreWriterTakesTheStoreLockOrder",
	"api/going.go#recordGoingRequest":               "api#TestEveryApiStoreWriterTakesTheStoreLockOrder",
	"api/issue_patch.go#writeIssueAttempt":          "api#TestEveryApiStoreWriterTakesTheStoreLockOrder",
	"api/asks.go#writeAskEdit":                      "api#TestEveryApiStoreWriterTakesTheStoreLockOrder",
	"api/comment_actions.go#editCommentAs":          "api#TestEveryApiStoreWriterTakesTheStoreLockOrder",
	"api/comment_delete.go#deleteCommentAs":         "api#TestEveryApiStoreWriterTakesTheStoreLockOrder",
	"api/message_corrections.go#editMessageAs":      "api#TestEveryApiStoreWriterTakesTheStoreLockOrder",
	"api/message_corrections.go#deleteMessageAs":    "api#TestEveryApiStoreWriterTakesTheStoreLockOrder",
	"api/artifact_removal.go#removeArtifactAttempt": "api#TestEveryObjectNodeWriterTakesTheStoreLockOrder",
	"graphcensus/backfill.go#writeEndedPreventions": "graphcensus#TestEveryBackfillBatchTakesTheStoreLockOrder",
	"graphcensus/orphans.go#StateStaleLensesGone":   "graphcensus#TestTheStaleLensSweepTakesTheStoreLockOrder",
	"graphstore/lens_catalogue.go#AddLensKind":      "graphstore#TestEveryStoreWriteTakesOneLockOrder",
}

var priorLockPlanSites = []string{
	"api/going.go#appendGoingEvent", "api/going.go#lockGoingRun", "api/going.go#goRunGone",
	"graphcensus/backfill.go#writeOwedRun", "graphcensus/backfill.go#writeRunFrames",
	"graphcensus/backfill.go#writeGoneRun", "graphstore/interaction.go#WriteRun",
	"graphstore/reasoning.go#Retarget",
}

var reasoningStateAndRunSites = []string{
	"api/reasoning_write.go#writeReasoningNodes", "api/reasoning_write.go#writeReasoningPointer",
	"api/reasoning_write.go#writeNodeState", "api/going.go#recordGoingRequest",
	"api/issue_patch.go#writeIssueAttempt", "api/asks.go#writeAskEdit",
	"api/comment_actions.go#editCommentAs", "api/comment_delete.go#deleteCommentAs",
	"api/message_corrections.go#editMessageAs", "api/message_corrections.go#deleteMessageAs",
	"api/artifact_removal.go#removeArtifactAttempt", "graphcensus/backfill.go#writeEndedPreventions",
	"graphcensus/orphans.go#StateStaleLensesGone", "graphstore/lens_catalogue.go#AddLensKind",
	"api/going.go#appendGoingEvent", "api/going.go#lockGoingRun", "api/going.go#goRunGone",
	"graphcensus/backfill.go#writeOwedRun", "graphcensus/backfill.go#writeRunFrames",
	"graphcensus/backfill.go#writeGoneRun", "graphstore/interaction.go#WriteRun",
	"graphstore/reasoning.go#Retarget",
}

func reasoningPlanCoverage(drivers map[string]string, prior []string) error {
	for _, site := range reasoningStateAndRunSites {
		_, current := drivers[site]
		previous := slices.Contains(prior, site)
		if !current && !previous {
			return fmt.Errorf("%s has no declaration owner", site)
		}
		if current && previous {
			return fmt.Errorf("%s belongs to both declaration owners", site)
		}
		if _, listed := storeWriteCallSites[site]; !listed {
			return fmt.Errorf("%s is missing from the store writer registry", site)
		}
	}
	return nil
}

// This source inventory supplements, rather than substitutes for, the real writer
// executions in integration's identically named test.
func TestEveryReasoningStateAndRunWriterHasATransactionPlan(t *testing.T) {
	if err := reasoningPlanCoverage(reasoningStateAndRunPlanDrivers, priorLockPlanSites); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(storeWriteFunctions, "WriteState") {
		t.Fatal("WriteState is missing from graphstoretest.WriteFunctions")
	}
	tests := map[string]map[string]bool{}
	for _, site := range slices.Sorted(maps.Keys(reasoningStateAndRunPlanDrivers)) {
		t.Run(site, func(t *testing.T) {
			driver := reasoningStateAndRunPlanDrivers[site]
			requireALockStepDriver(t, site, driver, tests)
			if storeWriteCallSites[site] != driver {
				t.Errorf("%s's lock driver is %s; want its transaction-plan driver %s", site, storeWriteCallSites[site], driver)
			}
			if site == "graphstore/lens_catalogue.go#AddLensKind" {
				requireCatalogueTransactionPlan(t)
			}
		})
	}
	t.Run("WriteState", requireStateTransactionPlan)
	t.Run("a key omitted from every list fails by name", func(t *testing.T) {
		drivers := maps.Clone(reasoningStateAndRunPlanDrivers)
		const omitted = "api/reasoning_write.go#writeNodeState"
		delete(drivers, omitted)
		if err := reasoningPlanCoverage(drivers, priorLockPlanSites); err == nil || !strings.Contains(err.Error(), omitted) {
			t.Fatalf("omitted-key control = %v; want a refusal naming %s", err, omitted)
		}
	})
}

// The database assertions for these eight actual sites execute in api's owning
// test binary, which loads the production read registry. These rows are only a
// source/inventory cross-check; they are not behavioral evidence for those sites.
func TestEveryPriorLockWriterHasATransactionPlan(t *testing.T) {
	t.Run("WriteFunctions", requirePriorLockPlanRefusals)
	tests := map[string]map[string]bool{}
	requireALockStepDriver(t, "prior-lock producers", "api#TestEveryPriorLockWriterOpensBeforeItsRowLock", tests)
	for _, name := range []string{"Retarget", "QueueFrameTuple", "WriteRun"} {
		if !slices.Contains(storeWriteFunctions, name) {
			t.Errorf("WriteFunctions no longer names prior-lock writer %s", name)
		}
	}
	for _, row := range []struct{ site, before, after, proof string }{
		{"api/going.go#appendGoingEvent", "beginGoingFrame", "QueueFrameTuple", "frame"},
		{"api/going.go#lockGoingRun", "LockInteraction", "WriteRun", "frame-without-node"},
		{"api/going.go#goRunGone", "beginGoingRun", "WriteState", "sweep"},
		{"graphcensus/backfill.go#writeOwedRun", "beginRunWrite", "WriteRun", "backfill-owed-run"},
		{"graphcensus/backfill.go#writeRunFrames", "beginRunWrite", "LockInteraction", "backfill-run-frames"},
		{"graphcensus/backfill.go#writeGoneRun", "beginRunWrite", "LockInteraction", "backfill-gone-run"},
		{"graphstore/interaction.go#WriteRun", "Register", "Write", "write-run"},
		{"graphstore/reasoning.go#Retarget", "EnableGraphTransaction", "planRetarget", "retarget"},
	} {
		t.Run(row.site, func(t *testing.T) {
			driver, listed := storeWriteCallSites[row.site]
			if !listed {
				t.Fatalf("prior-lock producer %s is absent from the writer inventory", row.site)
			}
			requireALockStepDriver(t, row.site, driver, tests)
			file, function, _ := strings.Cut(row.site, "#")
			path := filepath.Join(moduleRoot, "internal/dispatch", file)
			parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			var calls []string
			for _, declaration := range parsed.Decls {
				fn, ok := declaration.(*ast.FuncDecl)
				if !ok || fn.Name.Name != function {
					continue
				}
				ast.Inspect(fn.Body, func(node ast.Node) bool {
					if call, ok := node.(*ast.CallExpr); ok {
						switch name := call.Fun.(type) {
						case *ast.Ident:
							calls = append(calls, name.Name)
						case *ast.SelectorExpr:
							calls = append(calls, name.Sel.Name)
						}
					}
					return true
				})
			}
			first, second := slices.Index(calls, row.before), slices.Index(calls, row.after)
			if first < 0 || second < 0 || first >= second {
				t.Errorf("%s no longer registers its plan before its write: %v", row.site, calls)
			}
			t.Logf("supplementary inventory only; %s executes in api#TestEveryPriorLockWriterOpensBeforeItsRowLock/%s; existing lock driver %s",
				row.site, row.proof, driver)
		})
	}
}

func TestTheRetargetAndRunLockOrderHoldsUnderTheTransactionPlan(t *testing.T) {
	t.Run("has-kind-and-retarget-rows", func(t *testing.T) {
		for _, unsorted := range []bool{false, true} {
			t.Run(fmt.Sprintf("unsorted-lens-locks=%t", unsorted), func(t *testing.T) { priorLensRows(t, unsorted) })
		}
	})
	t.Run("ownerless-run-frames", func(t *testing.T) {
		for _, reversed := range []bool{false, true} {
			t.Run(fmt.Sprintf("run-row-first=%t", reversed), func(t *testing.T) { priorRunRows(t, reversed) })
		}
	})
}
