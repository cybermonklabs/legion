// Package floorwriters holds the register of the callers of the writers of a document's stored
// history: every declaration of a non-test file of package internal/dispatch/docs that names, in a
// selector (a call, a method value or a method expression), a method that historyWriters names on
// a type of package docs or of ygo's persistence package is a key of Callers with that method, with
// its class and the reason; and each key still names such a call. historyWriters is the table of
// internal/dispatch/docs/read_floor_test.go that names each method of docs.VersionedStore that
// stores to a document's history, which that file's TestEveryDurableWriterOfADocumentDecidesItsFloor
// holds to the store's whole method set.
//
// A page below a content shape's read version must not be served a document that holds the shape,
// on any process, so the document's read floor is stored before the write that introduces the
// shape commits (docs.PgVersioned.RaiseReadFloor and RaiseReadFloorTx). Each caller of a writer
// says what it does about that floor: a floor writer stores it first; a stored-content carrier
// stores content whose introduction already stored it; a delegation is the store passing one
// writer to another, whose own callers are judged; a repair restores a room's own state; a
// test-only injection writes none, so a row that needs a document without its floor uses it. A
// caller added to the package and not named fails until someone says which, and a key that names
// no such call any more is refused too.
//
// The writers are the census's keys, so the rule is judged in the pass of package docs whose files
// hold its test files, and reads the package's non-test files as the source; the package's plain
// pass, and every other package's, reports nothing. A declaration is named as every rule names one
// (astread.FuncName: a function by its name, a method as "Recv.Name"), and anything outside a
// function as "a package-level declaration"; a key is the file, from internal/dispatch, that
// declaration and the writer it names. The rule reports:
//
//   - each selector of a writer in a declaration that Callers does not name with that writer, at
//     the selector;
//   - a key no such selector has, at its declaration, else its file's package clause, else the
//     package clause of the package's first file, where the file is gone;
//   - a test pass whose files declare no census, a census that is no composite literal, and a key
//     of the census the rule cannot read as a string constant.
package floorwriters

import (
	"cmp"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"path"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each call of a writer of a document's history in a non-test file of package
// docs that Callers does not name, and each entry of Callers that names no such call.
var Analyzer = &analysis.Analyzer{
	Name: "floorwriters",
	Doc:  "reports a declaration of a non-test file of internal/dispatch/docs that names a writer of a document's history (a method historyWriters, read_floor_test.go, names, on a type of package docs or of ygo's persistence package) and that floorwriters.Callers does not name with that writer, and an entry of Callers that names no such call",
	Run:  run,
}

const (
	// docsPackage is the package whose source and test files the rule reads.
	docsPackage = report.ModulePath + "/internal/dispatch/docs"
	// persistencePackage is ygo's durable room store, whose VersionedPersistence docs.VersionedStore
	// embeds.
	persistencePackage = "github.com/reearth/ygo/persistence"
	// census is the test file's table whose keys are the writers.
	census = "historyWriters"
	// dispatchPrefix is the prefix a key's file drops.
	dispatchPrefix = "internal/dispatch/"
	// packageLevel is the name of a caller outside every function.
	packageLevel = "a package-level declaration"
)

// Class is what a caller of a writer of a document's history does about the document's read
// floor.
type Class string

const (
	// FloorWriter stores the read floor before its write commits: in its own transaction, or
	// through the page apply check that judged each commit it stores.
	FloorWriter Class = "floor writer"
	// StoredContent stores content whose introduction already stored the floor, or content that
	// lands only through the page apply check, which stores it then.
	StoredContent Class = "stored-content carrier"
	// Delegation is the store passing one writer to another, whose own callers are judged.
	Delegation Class = "delegation"
	// Repair restores a room's own state, which introduces nothing the room did not hold.
	Repair Class = "repair"
	// TestInjection is a test-only injection, which writes no floor.
	TestInjection Class = "test-only injection"
)

// Classes is every Class.
var Classes = []Class{FloorWriter, StoredContent, Delegation, Repair, TestInjection}

// Caller is one caller of a writer of a document's history: the file, from internal/dispatch, the
// declaration (astread.FuncName, or packageLevel), and the writer it names.
type Caller struct {
	File, Declaration, Writer string
}

// Decision is what a caller does about the document's read floor, and why.
type Decision struct {
	Class  Class
	Reason string
}

// Callers is every caller of a writer of a document's history, with its class and its reason.
var Callers = map[Caller]Decision{
	{"docs/flush.go", "Service.flushThrough", "AppendRoomUpdatesTx"}: {FloorWriter,
		"stores the room's queued browser updates in a durable writer's transaction; each committed in the room through the page apply check, which stored the floor before a frame that introduced a content shape committed"},
	{"docs/mutation.go", "Service.recordLiveOperation", "AppendUpdateTx"}: {FloorWriter,
		"the edits route, a suggestion's accept and an upload into an existing document: raises the floor in the write's own transaction (RaiseReadFloorTx) when its tree introduces a content shape, so the update and its floor commit together"},
	{"docs/upload_rebuild.go", "Service.rebuildUpload", "RebuildTx"}: {FloorWriter,
		"an upload's rebuild, in recordLiveOperation's transaction, whose raise of the floor covers the rebuilt tree"},
	{"docs/mutation.go", "Service.SeedText", "AppendUpdateTx"}: {FloorWriter,
		"a new document's first write, in its creation transaction: raises the floor there (RaiseReadFloorTx) when the seeded tree holds a content shape"},
	{"docs/rebuild.go", "Service.RebuildDocument", "RebuildTx"}: {FloorWriter,
		"a rebuild from supplied or stored Markdown, which creates every element it holds: raises the floor in the rebuild's transaction (RaiseReadFloorTx) when the rebuilt tree holds a content shape"},
	{"docs/websocket.go", "servicePersistenceAdapter.StoreUpdateStored", "AppendRoomFlush"}: {StoredContent,
		"the room's own persistence of the commits its update observer classified, each judged by the page apply check, which stored the floor before a frame that introduced a content shape committed, or carrying content already stored"},
	{"docs/websocket.go", "servicePersistenceAdapter.StoreUpdateStored", "AppendUpdatesWithCredit"}: {StoredContent,
		"the room's own persistence of a commit no class was recorded for, judged by the page apply check or carrying content already stored, as AppendRoomFlush's"},
	{"docs/websocket.go", "Service.storeParked", "AppendGuardedUpdate"}: {StoredContent,
		"a page's guarded bytes, which land only through the page apply check, which stores the floor when their landing introduces a content shape"},
	{"docs/websocket.go", "Service.storeParked", "AppendParkedUpdate"}: {StoredContent,
		"the room's parked bytes, which integrate only through a later commit the page apply check judges"},
	{"docs/persistence.go", "PgVersioned.AppendUpdate", "AppendUpdatesWithCredit"}: {Delegation,
		"ygo's append is a batch of one of AppendUpdatesWithCredit; the callers of AppendUpdate are judged as callers of a writer"},
	{"docs/flush.go", "Ledger.storeRepair", "AppendUpdateTx"}: {Repair,
		"a repair of the room's own state, which stores what the room already held and introduces no content shape"},
	{"docs/testhooks.go", "AppendRenderOnlySchemaViolationForTest", "AppendUpdate"}: {TestInjection,
		"a test-only injection of a crafted update, which writes no floor"},
	{"docs/testhooks.go", "AppendStoredChangeForTest", "AppendUpdate"}: {TestInjection,
		"a test-only injection of a crafted change, which writes no floor, so a row that needs a document holding a content shape without its floor uses it"},
	{"docs/testhooks.go", "appendSchemaInvalidUpdate", "AppendUpdate"}: {TestInjection,
		"a test-only injection of an update outside the schema, which writes no floor"},
	{"docs/testhooks.go", "appendTextEmbed", "AppendUpdate"}: {TestInjection,
		"a test-only injection of a crafted embed, which writes no floor"},
	{"docs/testhooks.go", "AppendNestedLinkForTest", "AppendUpdate"}: {TestInjection,
		"a test-only injection of a crafted link, which writes no floor"},
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != docsPackage {
		return nil, nil
	}
	var source []*ast.File
	tests := false
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			tests = true
			continue
		}
		source = append(source, file)
	}
	if !tests {
		return nil, nil
	}
	writers, ok := censusWriters(pass)
	if !ok {
		return nil, nil
	}

	found := map[Caller]bool{}
	files := map[string]*ast.File{}
	for _, file := range source {
		site, ok := report.SiteOf(pass, file.Package)
		if !ok {
			continue
		}
		relative := strings.TrimPrefix(site.Path, dispatchPrefix)
		files[relative] = file
		for _, declaration := range file.Decls {
			name := packageLevel
			if function, isFunction := declaration.(*ast.FuncDecl); isFunction {
				name = astread.FuncName(function)
			}
			ast.Inspect(declaration, func(node ast.Node) bool {
				selector, isSelector := node.(*ast.SelectorExpr)
				if !isSelector {
					return true
				}
				writer, isWriter := writerOf(pass, selector, writers)
				if !isWriter {
					return true
				}
				caller := Caller{File: relative, Declaration: name, Writer: writer}
				found[caller] = true
				if _, listed := Callers[caller]; !listed {
					report.Reportf(pass, selector.Sel.Pos(), "%s#%s calls %s, a writer of a document's history (%s), and floorwriters.Callers does not name it: classify the call as a floor writer, a stored-content carrier, a delegation, a repair or a test-only injection, with why it stores the document's read floor first or needs none",
						relative, name, writer, census)
				}
				return true
			})
		}
	}

	directory := strings.TrimPrefix(strings.TrimPrefix(docsPackage, report.ModulePath+"/"), dispatchPrefix)
	for _, caller := range slices.SortedFunc(maps.Keys(Callers), compareCallers) {
		if path.Dir(caller.File) != directory || found[caller] {
			continue
		}
		report.Absence(pass, declarationOf(files[caller.File], caller.Declaration), "floorwriters.Callers names %s#%s calling %s, which it calls nowhere: drop the entry, or name the declaration that calls it now",
			caller.File, caller.Declaration, caller.Writer)
	}
	return nil, nil
}

// censusWriters is each key of historyWriters, a map literal keyed by the writers' names. A census
// or a key in a form the rule cannot read is reported where it is, never passed over, and ok is
// false when the census is gone or is no composite literal.
func censusWriters(pass *analysis.Pass) (writers map[string]bool, ok bool) {
	value := astread.Value(pass.Files, census)
	if value == nil {
		report.Absence(pass, token.NoPos, "no test file of package docs declares %s with a value, so nothing names the writers of a document's history whose callers floorwriters.Callers classifies", census)
		return nil, false
	}
	literal, isLiteral := astread.Composite(pass, value, census, "the writers of a document's history it names")
	if !isLiteral {
		return nil, false
	}
	writers = map[string]bool{}
	for _, key := range astread.Keys(pass, literal, census, "a writer's name and what it stores") {
		writers[key.Name] = true
	}
	return writers, true
}

// writerOf is the writer selector names: a method (a value or an expression, never a field) whose
// name the census holds, on a type declared in package docs or in ygo's persistence package,
// through a pointer, an embedding or an interface alike.
func writerOf(pass *analysis.Pass, selector *ast.SelectorExpr, writers map[string]bool) (string, bool) {
	selection := pass.TypesInfo.Selections[selector]
	if selection == nil || selection.Kind() == types.FieldVal {
		return "", false
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok || !writers[method.Name()] {
		return "", false
	}
	receiver := method.Signature().Recv()
	if receiver == nil {
		return "", false
	}
	declared := types.Unalias(receiver.Type())
	if pointer, isPointer := declared.(*types.Pointer); isPointer {
		declared = types.Unalias(pointer.Elem())
	}
	named, isNamed := declared.(*types.Named)
	if !isNamed || named.Obj().Pkg() == nil {
		return "", false
	}
	switch named.Obj().Pkg().Path() {
	case docsPackage, persistencePackage:
		return method.Name(), true
	}
	return "", false
}

// declarationOf is where an entry that names declaration, a declaration of file, is reported once
// the rule no longer sees its call: the function's declaration, else file's package clause, else
// nowhere (token.NoPos) for a nil file, one gone from its package.
func declarationOf(file *ast.File, declaration string) token.Pos {
	if file == nil {
		return token.NoPos
	}
	for _, declared := range file.Decls {
		if function, ok := declared.(*ast.FuncDecl); ok && astread.FuncName(function) == declaration {
			return function.Pos()
		}
	}
	return file.Package
}

// compareCallers orders callers by file, declaration and writer.
func compareCallers(a, b Caller) int {
	return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Declaration, b.Declaration), cmp.Compare(a.Writer, b.Writer))
}
