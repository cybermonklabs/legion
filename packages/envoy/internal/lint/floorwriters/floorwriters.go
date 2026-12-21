// Package floorwriters holds the register of the callers of the writers of a document's stored
// history: every declaration of a non-test file of a package under internal/dispatch or cmd that
// names, in a selector (a call, a method value or a method expression), a method writers lists on a
// type of package internal/dispatch/docs or of ygo's persistence package is a key of Callers with
// that method, with its class and the reason; and each key still names such a call. writers is the
// keys of historyWriters, the table of internal/dispatch/docs/read_floor_test.go that names each
// method of docs.VersionedStore that stores to a document's history, which that file's
// TestEveryDurableWriterOfADocumentDecidesItsFloor holds to the store's whole method set.
//
// A page below a content shape's read version must not be served a document that holds the shape,
// on any process, so the document's read floor is stored before the write that introduces the
// shape commits (docs.PgVersioned.RaiseReadFloor and RaiseReadFloorTx). Each caller of a writer
// says what it does about that floor, by one class (Class): a floor writer raises it itself; a
// floor writer's step stores a floor writer's write in its place, which that writer then floors; a
// stored-content carrier stores what a room committed or will land, which the page apply check or
// the content's introducing write floored; a delegation is the store passing one writer to
// another, whose own callers are judged; a repair restores a room's own state; a test-only
// injection writes none, so a row that needs a document without its floor uses it. A caller added
// to those trees and not named fails until someone says which, and a key that names no such call
// any more is refused too. The class and the reason are prose, which nothing here holds to the
// code: TestEveryIntroductionOfAContentShapeStoresTheFloorFirst (read_floor_test.go) holds that
// each writer that can introduce a content shape stores the floor before the write commits.
//
// A write that gives a document its first widened content reads the creation hold
// (creationhold.Read) in its own transaction before it raises the floor, so a write the hold
// refuses leaves no floor. So every declaration that names RaiseReadFloorTx is a key of Callers
// too, of the class HoldBeforeFloor, whose HoldRead names the declaration of its file that makes
// that read: the caller itself, which calls creationhold.Read before its raise, or the declaration
// that calls creationhold.Read and then calls the caller.
//
// Each package's pass judges its own non-test files, so a caller is reported in the pass of the
// package that holds it, docs, api or a command alike. historyWriters is a test file's table,
// which only the pass of docs whose files hold its test files can read, so the rule holds its own
// list of the writers' names (writers), and that pass holds the two equal: every other pass judges
// by the same names. A declaration is named as every rule names one (astread.FuncName: a function
// by its name, a method as "Recv.Name"), and anything outside a function as "a package-level
// declaration"; a key is the file, from internal/dispatch where it lives under it and from the
// module otherwise, that declaration and the writer it names. The rule reports:
//
//   - each selector of a writer, or of RaiseReadFloorTx, in a declaration that Callers does not
//     name with that method, at the selector;
//   - each selector of RaiseReadFloorTx whose key is not of HoldBeforeFloor, names no HoldRead, or
//     names a HoldRead that makes no creationhold.Read before the raise, at the selector;
//   - a key no such selector has, in the pass of the package of its file's directory: at its
//     declaration, else its file's package clause, else the package clause of the package's first
//     file, where the file is gone. A key whose package is gone has no pass, and this package's
//     TestEveryEntryNamesAFileOfTheModuleWithItsClassAndReason reports it, as it does every key
//     whose file is gone;
//   - in docs' test pass: a pass whose files declare no census, a census that is no composite
//     literal, a key of the census the rule cannot read as a string constant, a key writers does
//     not list, at the key, and a name writers lists that the census does not, at the census.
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

// Analyzer reports each call of a writer of a document's history in a non-test file of a package
// under internal/dispatch or cmd that Callers does not name, each entry of Callers that names no
// such call, and a census of docs that names other writers than the rule does.
var Analyzer = &analysis.Analyzer{
	Name: "floorwriters",
	Doc:  "reports a declaration of a non-test file of internal/dispatch or cmd that names a writer of a document's history (a method of floorwriters' list of writers, which historyWriters of internal/dispatch/docs/read_floor_test.go names too, on a type of package docs or of ygo's persistence package), or docs' RaiseReadFloorTx, and that floorwriters.Callers does not name with that method, a raise of the floor whose entry names no creation hold read (creationhold.Read) that comes before it, an entry of Callers that names no such call, and a historyWriters that names other writers than the list",
	Run:  run,
}

const (
	// docsPackage declares the store, and its test files the census.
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
	// floorRaise is docs' raise of a document's read floor in a write's own transaction.
	floorRaise = "RaiseReadFloorTx"
	// creationholdPackage reads the creation hold (creationhold.Read).
	creationholdPackage = report.ModulePath + "/internal/dispatch/creationhold"
)

// judged are the directories of the module, each with every package below it, whose non-test
// files the rule reads: the Dispatch tree and the commands.
var judged = []string{"internal/dispatch", "cmd"}

// writers is each method of docs.VersionedStore that stores to a document's history, by its name:
// the keys of historyWriters, sorted.
var writers = []string{
	"AppendGuardedUpdate",
	"AppendParkedUpdate",
	"AppendRoomFlush",
	"AppendRoomUpdatesTx",
	"AppendUpdate",
	"AppendUpdateTx",
	"AppendUpdatesWithCredit",
	"PruneAfter",
	"RebuildTx",
}

// Class is what a caller of a writer of a document's history does about the document's read
// floor.
type Class string

const (
	// FloorWriter raises the read floor itself, in its write's own transaction (RaiseReadFloorTx),
	// when the tree it stores introduces a content shape, so the write and its floor commit
	// together.
	FloorWriter Class = "floor writer"
	// FloorWriterStep stores a floor writer's write in that writer's place, inside its
	// transaction, and raises no floor itself: the floor writer raises it after the step, for the
	// tree the step stores.
	FloorWriterStep Class = "floor writer's step"
	// StoredContent stores what a room commits, or will land, and introduces nothing itself: the
	// page apply check judges each commit of a page's frame and each guarded landing, and stores
	// the floor before one that introduces a content shape commits, and any other commit carries
	// content whose introducing write stored the floor first.
	StoredContent Class = "stored-content carrier"
	// Delegation is the store passing one writer to another, whose own callers are judged.
	Delegation Class = "delegation"
	// Repair restores a room's own state, which introduces nothing the room did not hold.
	Repair Class = "repair"
	// TestInjection is a test-only injection, which writes no floor.
	TestInjection Class = "test-only injection"
	// HoldBeforeFloor raises the read floor (RaiseReadFloorTx) only after the creation hold's
	// read (creationhold.Read) judged the write's first widened content in the write's own
	// transaction, so a write the hold refuses leaves no floor; its entry's HoldRead names the
	// declaration that makes that read.
	HoldBeforeFloor Class = "hold before floor"
)

// Classes is every Class.
var Classes = []Class{FloorWriter, FloorWriterStep, StoredContent, Delegation, Repair, TestInjection, HoldBeforeFloor}

// Caller is one caller of a writer of a document's history, or of RaiseReadFloorTx: the file, from
// internal/dispatch where it lives under it and from the module otherwise, the declaration
// (astread.FuncName, or packageLevel), and the method it names.
type Caller struct {
	File, Declaration, Writer string
}

// Decision is what a caller does about the document's read floor, and why. HoldRead is, for a
// caller of RaiseReadFloorTx, the declaration of the caller's file that reads the creation hold
// before the raise: the caller itself, or the declaration that calls creationhold.Read and then
// calls the caller.
type Decision struct {
	Class    Class
	Reason   string
	HoldRead string
}

// Callers is every caller of a writer of a document's history, and of RaiseReadFloorTx, with its
// class and its reason.
var Callers = map[Caller]Decision{
	{"docs/mutation.go", "Service.recordLiveOperation", "AppendUpdateTx"}: {Class: FloorWriter,
		Reason: "records every joined write of a document, through applyLiveOperation (the edits route, SetBlockBody through applyLive, a suggestion's accept, an upload into an existing document) or applyMargin: raises the floor in the write's own transaction (RaiseReadFloorTx) when its tree introduces a content shape, so the update and its floor commit together"},
	{"docs/mutation.go", "Service.recordLiveOperation", floorRaise}: {Class: HoldBeforeFloor, HoldRead: "Service.applyLiveOperation",
		Reason: "raises the floor of the shape a joined write introduces; applyLiveOperation read the creation hold in the write's transaction first where the write gives the document its first widened content, and refused the write the hold held"},
	{"docs/mutation.go", "Service.SeedText", "AppendUpdateTx"}: {Class: FloorWriter,
		Reason: "a new document's first write, in its creation transaction: raises the floor there (RaiseReadFloorTx) when the seeded tree holds a content shape"},
	{"docs/mutation.go", "Service.SeedText", floorRaise}: {Class: HoldBeforeFloor, HoldRead: "Service.SeedText",
		Reason: "a new document's seed holding widened content: reads the creation hold in the creation transaction before its append and its floor"},
	{"docs/rebuild.go", "Service.RebuildDocument", "RebuildTx"}: {Class: FloorWriter,
		Reason: "a rebuild from supplied or stored Markdown, which creates every element it holds: raises the floor in the rebuild's transaction (RaiseReadFloorTx) when the rebuilt tree holds a content shape"},
	{"docs/rebuild.go", "Service.RebuildDocument", floorRaise}: {Class: HoldBeforeFloor, HoldRead: "Service.RebuildDocument",
		Reason: "a rebuild from supplied Markdown that gives the document widened content its latest version holds none of: reads the creation hold in the rebuild's transaction before it replaces the history and raises the floor"},
	{"docs/upload_rebuild.go", "Service.rebuildUpload", "RebuildTx"}: {Class: FloorWriterStep,
		Reason: "stores an upload's, an edit's or the decisions step's write past the decode cap as a fresh history in place of recordLiveOperation's append, in its transaction: recordLiveOperation then raises the floor from the tree the write left, which is the tree this seed holds, not the history the rebuild replaces"},
	{"docs/flush.go", "Service.flushThrough", "AppendRoomUpdatesTx"}: {Class: StoredContent,
		Reason: "stores, in a durable writer's transaction and ahead of its own update, the room's updates no writer stored yet: commits the room took, each judged by the page apply check, which stored the floor before one that introduced a content shape committed, or carrying content whose introducing write stored it already"},
	{"docs/websocket.go", "servicePersistenceAdapter.StoreUpdateStored", "AppendRoomFlush"}: {Class: StoredContent,
		Reason: "the room's own persistence of the commits its update observer classified, each judged by the page apply check, which stored the floor before a frame that introduced a content shape committed, or carrying content already stored"},
	{"docs/websocket.go", "servicePersistenceAdapter.StoreUpdateStored", "AppendUpdatesWithCredit"}: {Class: StoredContent,
		Reason: "the room's own persistence of a commit no class was recorded for, judged by the page apply check or carrying content already stored, as AppendRoomFlush's"},
	{"docs/websocket.go", "Service.storeParked", "AppendGuardedUpdate"}: {Class: StoredContent,
		Reason: "a page's guarded bytes, which land only through the page apply check, which stores the floor when their landing introduces a content shape"},
	{"docs/websocket.go", "Service.storeParked", "AppendParkedUpdate"}: {Class: StoredContent,
		Reason: "the room's parked bytes, which integrate only through a later commit the page apply check judges"},
	{"docs/persistence.go", "PgVersioned.AppendUpdate", "AppendUpdatesWithCredit"}: {Class: Delegation,
		Reason: "ygo's append is a batch of one of AppendUpdatesWithCredit; the callers of AppendUpdate are judged as callers of a writer"},
	{"docs/flush.go", "Ledger.storeRepair", "AppendUpdateTx"}: {Class: Repair,
		Reason: "a repair of the room's own state, which stores what the room already held and introduces no content shape"},
	{"docs/testhooks.go", "AppendRenderOnlySchemaViolationForTest", "AppendUpdate"}: {Class: TestInjection,
		Reason: "a test-only injection of a crafted update, which writes no floor"},
	{"docs/testhooks.go", "AppendStoredChangeForTest", "AppendUpdate"}: {Class: TestInjection,
		Reason: "a test-only injection of a crafted change, which writes no floor, so a row that needs a document holding a content shape without its floor uses it"},
	{"docs/testhooks.go", "appendSchemaInvalidUpdate", "AppendUpdate"}: {Class: TestInjection,
		Reason: "a test-only injection of an update outside the schema, which writes no floor"},
	{"docs/testhooks.go", "appendTextEmbed", "AppendUpdate"}: {Class: TestInjection,
		Reason: "a test-only injection of a crafted embed, which writes no floor"},
	{"docs/testhooks.go", "AppendNestedLinkForTest", "AppendUpdate"}: {Class: TestInjection,
		Reason: "a test-only injection of a crafted link, which writes no floor"},
}

func run(pass *analysis.Pass) (any, error) {
	within, ok := strings.CutPrefix(pass.Pkg.Path(), report.ModulePath+"/")
	if !ok || !slices.ContainsFunc(judged, func(dir string) bool { return within == dir || strings.HasPrefix(within, dir+"/") }) {
		return nil, nil
	}
	found := map[Caller]bool{}
	files := map[string]*ast.File{}
	tests := false
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			tests = true
			continue
		}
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
				writer, isWriter := methodOf(pass, selector, writers)
				raise := false
				if !isWriter {
					if writer, raise = methodOf(pass, selector, []string{floorRaise}); !raise {
						return true
					}
				}
				caller := Caller{File: relative, Declaration: name, Writer: writer}
				found[caller] = true
				decision, listed := Callers[caller]
				switch {
				case !listed && raise:
					report.Reportf(pass, selector.Sel.Pos(), "%s#%s calls %s, which raises a document's read floor, and floorwriters.Callers does not name it: class it %s, naming in HoldRead the declaration of its file whose creationhold.Read comes before the raise",
						relative, name, writer, HoldBeforeFloor)
				case !listed:
					report.Reportf(pass, selector.Sel.Pos(), "%s#%s calls %s, a writer of a document's history (%s), and floorwriters.Callers does not name it: classify the call as a floor writer, a floor writer's step, a stored-content carrier, a delegation, a repair or a test-only injection, with why it stores the document's read floor first or needs none",
						relative, name, writer, census)
				case raise && !holdReadPrecedes(pass, file, name, decision, selector.Sel.Pos()):
					report.Reportf(pass, selector.Sel.Pos(), "%s#%s raises a document's read floor (%s) with no creation hold read before it: its entry in floorwriters.Callers must be of the class %s and name in HoldRead the declaration of its file that calls creationhold.Read before the raise",
						relative, name, writer, HoldBeforeFloor)
				}
				return true
			})
		}
	}
	if tests && pass.Pkg.Path() == docsPackage {
		holdCensus(pass)
	}

	directory := strings.TrimPrefix(within, dispatchPrefix)
	for _, caller := range slices.SortedFunc(maps.Keys(Callers), compareCallers) {
		if path.Dir(caller.File) != directory || found[caller] {
			continue
		}
		report.Absence(pass, declarationOf(files[caller.File], caller.Declaration), "floorwriters.Callers names %s#%s calling %s, which it calls nowhere: drop the entry, or name the declaration that calls it now",
			caller.File, caller.Declaration, caller.Writer)
	}
	return nil, nil
}

// holdCensus holds historyWriters, a map literal of docs' test files keyed by the writers' names,
// to writers. A census or a key in a form the rule cannot read is reported where it is, never
// passed over; a key writers does not list at the key, and a name writers lists that the census
// does not at the census's literal.
func holdCensus(pass *analysis.Pass) {
	value := astread.Value(pass.Files, census)
	if value == nil {
		report.Absence(pass, token.NoPos, "no test file of package docs declares %s with a value, so nothing holds floorwriters' list of writers to the methods of VersionedStore that store to a document's history", census)
		return
	}
	literal, isLiteral := astread.Composite(pass, value, census, "the writers of a document's history it names")
	if !isLiteral {
		return
	}
	named := map[string]bool{}
	for _, key := range astread.Keys(pass, literal, census, "a writer's name and what it stores") {
		named[key.Name] = true
		if !slices.Contains(writers, key.Name) {
			report.Reportf(pass, key.At, "%s names %s, which floorwriters' list of writers does not: add it to that list (internal/lint/floorwriters), so the pass of every package judges its callers", census, key.Name)
		}
	}
	for _, writer := range writers {
		if !named[writer] {
			report.Reportf(pass, literal.Pos(), "floorwriters' list of writers names %s, which %s does not: name it there with what it stores, or take it out of the list", writer, census)
		}
	}
}

// methodOf is the method of names that selector names: a method (a value or an expression, never a
// field) on a type declared in package docs or in ygo's persistence package, through a pointer, an
// embedding or an interface alike.
func methodOf(pass *analysis.Pass, selector *ast.SelectorExpr, names []string) (string, bool) {
	selection := pass.TypesInfo.Selections[selector]
	if selection == nil || selection.Kind() == types.FieldVal {
		return "", false
	}
	method, ok := selection.Obj().(*types.Func)
	if !ok || !slices.Contains(names, method.Name()) {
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

// holdReadPrecedes reports whether decision, the entry of caller, a declaration of file that
// raises the read floor at raise, names the creation hold read that comes before the raise: it is
// of HoldBeforeFloor, and its HoldRead is a function of file that calls creationhold.Read, before
// raise where HoldRead is caller itself, and before its call of caller otherwise.
func holdReadPrecedes(pass *analysis.Pass, file *ast.File, caller string, decision Decision, raise token.Pos) bool {
	if decision.Class != HoldBeforeFloor || decision.HoldRead == "" {
		return false
	}
	var reader *ast.FuncDecl
	for _, declared := range file.Decls {
		if function, ok := declared.(*ast.FuncDecl); ok && astread.FuncName(function) == decision.HoldRead {
			reader = function
		}
	}
	if reader == nil {
		return false
	}
	_, callee, _ := strings.Cut(caller, ".")
	if callee == "" {
		callee = caller
	}
	read := token.NoPos
	ast.Inspect(reader, func(node ast.Node) bool {
		call, isCall := node.(*ast.CallExpr)
		if !isCall {
			return true
		}
		switch {
		case !read.IsValid() && readsTheHold(pass, call):
			read = call.Pos()
		case read.IsValid() && decision.HoldRead != caller && calls(call, callee):
			raise = call.Pos()
			return false
		}
		return true
	})
	return read.IsValid() && read < raise && (decision.HoldRead == caller || reader.Body.Pos() <= raise && raise < reader.Body.End())
}

// readsTheHold reports whether call is a call of creationhold.Read, or of creationhold.ReadFailing,
// which is Read with the seam a test fails one read by.
func readsTheHold(pass *analysis.Pass, call *ast.CallExpr) bool {
	selector, isSelector := call.Fun.(*ast.SelectorExpr)
	if !isSelector {
		return false
	}
	function, isFunction := pass.TypesInfo.Uses[selector.Sel].(*types.Func)
	return isFunction && (function.Name() == "Read" || function.Name() == "ReadFailing") &&
		function.Pkg() != nil && function.Pkg().Path() == creationholdPackage
}

// calls reports whether call calls a function or a method named name.
func calls(call *ast.CallExpr, name string) bool {
	switch callee := call.Fun.(type) {
	case *ast.SelectorExpr:
		return callee.Sel.Name == name
	case *ast.Ident:
		return callee.Name == name
	}
	return false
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
