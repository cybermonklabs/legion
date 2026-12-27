package docs

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

const pmdocImport = "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

type rendererEntry int

const (
	entryUnsearched rendererEntry = iota
	entryPlaced
	entrySearching
)

var rendererEntries = map[string]rendererEntry{
	"Render":                    entrySearching,
	"RenderWithBlockOffsets":    entrySearching,
	"RenderWithLayout":          entrySearching,
	"Splice":                    entrySearching,
	"NearestLosses":             entrySearching,
	"LossyAsBaseBytes":          entrySearching,
	"Spell":                     entrySearching,
	"RenderingOf":               entryUnsearched,
	"ReadBack":                  entrySearching,
	"ReadBackBlock":             entrySearching,
	"NewMisread":                entrySearching,
	"RefuseMisreadDocument":     entrySearching,
	"RefuseMisreadWrite":        entrySearching,
	"RefuseMisreadStored":       entrySearching,
	"AgreeWithReadBack":         entrySearching,
	"MoveBlock":                 entrySearching,
	"FragmentReadsAs":           entryUnsearched,
	"ParseForWrite":             entrySearching,
	"ParseWritten":              entrySearching,
	"ParseWrittenAsReplacement": entrySearching,
	"RenderUnsearched":          entryUnsearched,
	"RenderUnsearchedReading":   entryUnsearched,
	"SpliceUnsearched":          entryUnsearched,
	"FirstChoice":               entryUnsearched,
	"BaseBytes":                 entryUnsearched,
	"BaseBytesWithOffsets":      entryUnsearched,
	"BaseOutcome":               entryUnsearched,
}

var spellingsSearches = map[string]int{
	"Spell":                     2,
	"SpellBeside":               3,
	"Fill":                      2,
	"Render":                    2,
	"NearestLosses":             2,
	"LossyAsBaseBytes":          2,
	"RefuseMisreadWrite":        3,
	"NewMisread":                3,
	"RefuseMisreadStored":       5,
	"ReadBackBlock":             2,
	"AgreeWithReadBack":         6,
	"ParseForWrite":             3,
	"ParseWritten":              3,
	"ParseWrittenAsReplacement": 2,
}

func rendererCall(call *ast.CallExpr, pmdocName string, packages map[string]bool) (string, rendererEntry, bool) {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	if !ok {
		return "", 0, false
	}
	name := selector.Sel.Name
	entry, listed := rendererEntries[name]
	if ident, ok := selector.X.(*ast.Ident); ok && packages[ident.Name] {
		if !listed || ident.Name != pmdocName {
			return "", 0, false
		}
		return "pmdoc." + name, entry, true
	}
	args := len(call.Args)
	if count, searches := spellingsSearches[name]; searches && args == count && pmdocName != "" {
		return "Spellings." + name, entryPlaced, true
	}
	if !listed {
		return "", 0, false
	}
	switch name {
	case "RenderWithBlockOffsets", "RenderWithLayout", "FirstChoice":
		return "ValidDocument." + name, entry, args == 0
	case "RenderUnsearched":
		if args == 0 {
			return "ValidDocument.RenderUnsearched", entry, true
		}
		return "SpanBudget.RenderUnsearched", entry, args == 1 && pmdocName != ""
	case "RenderUnsearchedReading":
		return "ValidDocument.RenderUnsearchedReading", entry, args == 1
	case "SpliceUnsearched":
		return "Layout.SpliceUnsearched", entry, args == 4
	case "Splice":
		return "Layout.Splice", entry, args == 4
	case "Render":
		return "SpanBudget.Render", entry, args == 1 && pmdocName != ""
	case "Spell":
		return "Form.Spell", entryPlaced, args == 1 && pmdocName != ""
	}
	return "", 0, false
}

func rendererReference(selector *ast.SelectorExpr, pmdocName string) (string, rendererEntry, bool) {
	ident, ok := selector.X.(*ast.Ident)
	if !ok || pmdocName == "" || ident.Name != pmdocName {
		return "", 0, false
	}
	entry, listed := rendererEntries[selector.Sel.Name]
	return "pmdoc." + selector.Sel.Name, entry, listed
}

type rendererCaller struct {
	key     string
	entries map[string]rendererEntry
}

func rendererCallers(root string) ([]rendererCaller, error) {
	callers := map[string]*rendererCaller{}
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			name := entry.Name()
			if path != root && (name == "testdata" || name == "vendor" || name == "node_modules" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		dir, err := filepath.Rel(root, filepath.Dir(path))
		if err != nil {
			return err
		}
		dir = filepath.ToSlash(dir)
		if dir == "internal/dispatch/pmdoc" {
			return nil
		}
		source, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		file, err := parser.ParseFile(token.NewFileSet(), path, source, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		pmdocName, packages := "", map[string]bool{}
		for _, spec := range file.Imports {
			importPath, _ := strconv.Unquote(spec.Path.Value)
			name := importPath[strings.LastIndex(importPath, "/")+1:]
			if spec.Name != nil {
				name = spec.Name.Name
			}
			packages[name] = true
			if importPath == pmdocImport {
				pmdocName = name
			}
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			key := dir + "." + funcKey(fn)
			found := map[string]rendererEntry{}
			called := map[*ast.SelectorExpr]bool{}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.CallExpr:
					if name, entry, ok := rendererCall(node, pmdocName, packages); ok {
						found[name] = entry
					}
					if selector, ok := node.Fun.(*ast.SelectorExpr); ok {
						called[selector] = true
					}
				case *ast.SelectorExpr:
					if called[node] {
						return true
					}
					if name, entry, ok := rendererReference(node, pmdocName); ok {
						found[name] = entry
					}
				}
				return true
			})
			if len(found) == 0 {
				continue
			}
			caller := callers[key]
			if caller == nil {
				caller = &rendererCaller{key: key, entries: map[string]rendererEntry{}}
				callers[key] = caller
			}
			for name, entry := range found {
				caller.entries[name] = entry
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]rendererCaller, 0, len(callers))
	for _, caller := range callers {
		out = append(out, *caller)
	}
	slices.SortFunc(out, func(a, b rendererCaller) int { return strings.Compare(a.key, b.key) })
	return out, nil
}

func funcKey(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	recv := fn.Recv.List[0].Type
	if star, ok := recv.(*ast.StarExpr); ok {
		recv = star.X
	}
	switch recv := recv.(type) {
	case *ast.IndexExpr:
		return fmt.Sprint(recv.X) + "." + fn.Name.Name
	case *ast.Ident:
		return recv.Name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

type callerRule int

const (
	ruleUnsearched callerRule = iota + 1
	rulePlace
	ruleExempt
)

type rendererCallerRow struct {
	rule callerRule
	how  string
}

func rendererCallerProblems(callers []rendererCaller, table map[string]rendererCallerRow) []string {
	var problems []string
	seen := map[string]bool{}
	for _, caller := range callers {
		seen[caller.key] = true
		row, listed := table[caller.key]
		if !listed {
			problems = append(problems, fmt.Sprintf("%s calls %s and is missing from the table", caller.key, entryNames(caller.entries)))
			continue
		}
		for name, entry := range caller.entries {
			switch {
			case entry == entrySearching && row.rule != ruleExempt:
				problems = append(problems, fmt.Sprintf("%s calls %s, which searches with no place", caller.key, name))
			case entry == entryPlaced && row.rule != rulePlace && row.rule != ruleExempt:
				problems = append(problems, fmt.Sprintf("%s calls %s, which searches, and its row does not mark it as spelling within a place", caller.key, name))
			}
		}
	}
	for key := range table {
		if !seen[key] {
			problems = append(problems, fmt.Sprintf("the table's row %s names no caller", key))
		}
	}
	slices.Sort(problems)
	return problems
}

func entryNames(entries map[string]rendererEntry) string {
	names := make([]string, 0, len(entries))
	for name := range entries {
		names = append(names, name)
	}
	slices.Sort(names)
	return strings.Join(names, ", ")
}

// TestEveryCallerOfTheRendererMeetsTheSearchRule lists every caller of pmdoc's renderer entry
// points in packages/envoy's non-test files (rendererCallers) and holds each to its row of
// rendererCallerTable: no caller missing, none that searches with no place unless it is exempt,
// and none that spells without its row marking it as spelling within a place. The table is the
// pull request's list of callers. A planted caller no row names fails the same check, whichever
// entry point it calls.
func TestEveryCallerOfTheRendererMeetsTheSearchRule(t *testing.T) {
	t.Parallel()
	root := testcheckout.In(t, filepath.Join("..", "..", ".."))
	callers, err := rendererCallers(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(callers) < len(rendererCallerTable)/2 {
		t.Fatalf("found %d callers of pmdoc's renderer under %s, where the table lists %d: the scan read too little", len(callers), root, len(rendererCallerTable))
	}
	if problems := rendererCallerProblems(callers, rendererCallerTable); len(problems) > 0 {
		t.Errorf("the renderer's callers break the search rule:\n%s", strings.Join(problems, "\n"))
	}

	t.Run("a planted caller no row names fails", func(t *testing.T) {
		planted := t.TempDir()
		dir := filepath.Join(planted, "internal", "dispatch", "docs")
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		source := "package docs\n\nimport \"" + pmdocImport + "\"\n\n" +
			"func plantedRead(tree *pmdoc.Node) (string, error) { return pmdoc.Render(tree) }\n\n" +
			"func plantedWeigh(tree *pmdoc.Node) (string, error) { return pmdoc.BaseBytes(tree) }\n\n" +
			"func plantedSearch(memo *pmdoc.Spellings, form pmdoc.Form, tree *pmdoc.Node) ([]pmdoc.Loss, error) { return memo.NearestLosses(form, tree) }\n"
		if err := os.WriteFile(filepath.Join(dir, "planted.go"), []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
		callers, err := rendererCallers(planted)
		if err != nil {
			t.Fatal(err)
		}
		want := []string{
			"internal/dispatch/docs.plantedRead calls pmdoc.Render and is missing from the table",
			"internal/dispatch/docs.plantedSearch calls Spellings.NearestLosses and is missing from the table",
			"internal/dispatch/docs.plantedWeigh calls pmdoc.BaseBytes and is missing from the table",
		}
		if problems := rendererCallerProblems(callers, nil); !slices.Equal(problems, want) {
			t.Fatalf("the planted callers' problems are %q, want each missing from the table, %q", problems, want)
		}
		unsearched := map[string]rendererCallerRow{}
		for _, name := range []string{"plantedRead", "plantedWeigh", "plantedSearch"} {
			unsearched["internal/dispatch/docs."+name] = rendererCallerRow{ruleUnsearched, "planted"}
		}
		want = []string{
			"internal/dispatch/docs.plantedRead calls pmdoc.Render, which searches with no place",
			"internal/dispatch/docs.plantedSearch calls Spellings.NearestLosses, which searches, and its row does not mark it as spelling within a place",
		}
		if problems := rendererCallerProblems(callers, unsearched); !slices.Equal(problems, want) {
			t.Fatalf("the planted callers listed as unsearched give %q, want the search with no place and the search within one named, %q", problems, want)
		}
	})
}

type importedNames struct{}

func (importedNames) Import(path string) (*types.Package, error) {
	imported := types.NewPackage(path, path[strings.LastIndex(path, "/")+1:])
	imported.MarkComplete()
	return imported, nil
}

func unplacedSearches(t *testing.T, dir, planted string) []string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(dir, "*.go"))
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	add := func(path string, source any) {
		file, err := parser.ParseFile(fset, path, source, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, file)
	}
	for _, path := range paths {
		if !strings.HasSuffix(path, "_test.go") {
			add(path, nil)
		}
	}
	if planted != "" {
		add("planted.go", planted)
	}
	info := types.Info{Defs: map[*ast.Ident]types.Object{}, Uses: map[*ast.Ident]types.Object{}}
	config := types.Config{Importer: importedNames{}, Error: func(error) {}}
	pmdocPackage, _ := config.Check(pmdocImport, fset, files, &info)
	uses := map[types.Object][]types.Object{}
	unplaced := map[types.Object]bool{}
	for _, file := range files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			caller := info.Defs[fn.Name]
			placed := map[*ast.Ident]bool{}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				switch node := node.(type) {
				case *ast.CallExpr:
					name, callee := calledIn(node, info, pmdocPackage)
					if callee == nil {
						return true
					}
					isNil := func(at int) bool {
						ident, ok := node.Args[at].(*ast.Ident)
						return ok && ident.Name == "nil"
					}
					handedOn := func(at int) bool {
						ident, ok := node.Args[at].(*ast.Ident)
						return ok && fn.Type.Params.Pos() <= info.Uses[ident].Pos() && info.Uses[ident].Pos() < fn.Type.Params.End()
					}
					if callee.Name() == "newSpellBudget" && isNil(0) {
						unplaced[caller] = true
					}
					signature := callee.Type().(*types.Signature)
					for at := range min(signature.Params().Len(), len(node.Args)) {
						if strings.HasSuffix(signature.Params().At(at).Type().String(), ".searcher") && !isNil(at) && !handedOn(at) {
							placed[name] = true
						}
					}
				case *ast.Ident:
					if used, ok := info.Uses[node].(*types.Func); ok && used.Pkg() == pmdocPackage && !placed[node] {
						uses[caller] = append(uses[caller], used)
					}
				}
				return true
			})
		}
	}
	for grew := true; grew; {
		grew = false
		for caller, used := range uses {
			if !unplaced[caller] && slices.ContainsFunc(used, func(callee types.Object) bool { return unplaced[callee] }) {
				unplaced[caller], grew = true, true
			}
		}
	}
	var names []string
	for function := range unplaced {
		if function.Exported() {
			names = append(names, function.Name())
		}
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func calledIn(call *ast.CallExpr, info types.Info, of *types.Package) (*ast.Ident, *types.Func) {
	var name *ast.Ident
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		name = fun
	case *ast.SelectorExpr:
		name = fun.Sel
	default:
		return nil, nil
	}
	callee, ok := info.Uses[name].(*types.Func)
	if !ok || callee.Pkg() != of {
		return nil, nil
	}
	return name, callee
}

func TestTheRendererEntriesNameEverySearchPmdocRunsWithNoPlace(t *testing.T) {
	t.Parallel()
	dir := testcheckout.In(t, filepath.Join("..", "pmdoc"))
	found := unplacedSearches(t, dir, "")
	for _, name := range found {
		if entry, listed := rendererEntries[name]; !listed || entry != entrySearching {
			t.Errorf("pmdoc's %s searches for spellings with no place, and rendererEntries does not list it as searching", name)
		}
	}
	for name, entry := range rendererEntries {
		if entry == entrySearching && !slices.Contains(found, name) {
			t.Errorf("rendererEntries lists %s as searching with no place, and no function of pmdoc by that name does", name)
		}
	}
	planted := "package pmdoc\n\nfunc PlantedMove(doc *Node) (*Node, error) { return AgreeWithReadBack(doc, doc, 0, 0, false) }\n"
	if found := unplacedSearches(t, dir, planted); !slices.Contains(found, "PlantedMove") {
		t.Errorf("the scan of a planted function that searches with no place found %q, want PlantedMove among them", found)
	}
}

var rendererCallerTable = map[string]rendererCallerRow{
	"internal/dispatch/docs.roomRendering.splice": {ruleUnsearched,
		"the commit note splices the blocks a commit changed or inserted, each read back at its first reading; where one does not read back the room keeps no rendering"},
	"internal/dispatch/docs.roomRendering.renderWhole": {ruleUnsearched,
		"the commit note's whole render, reading back only the blocks the commit changed or inserted; the room keeps no rendering where one does not read back or a block it did not read holds a candidate"},
	"internal/dispatch/docs.unsearchedValidRendering": {ruleUnsearched,
		"a room's load, a socket's admission, a read's first render and a cold fold's: every block read back at its first reading, the rendering kept only where each reads back"},
	"internal/dispatch/docs.Service.spellRead": {rulePlace,
		"a read of a room or a stored document that keeps no rendering spells within a read place it takes, outside every lock, seeded from the latest stored version; inside a transaction it spells through the request's run (spellInRun); reads of one room version or stored state share the spelling"},
	"internal/dispatch/docs.Service.spelledReadRendering": {ruleUnsearched,
		"a read's spelling of a tree that holds no candidate renders it once, which reads nothing back"},
	"internal/dispatch/docs.Service.spellInRunAs": {rulePlace,
		"the request's run: a write's spelling before its lock within the write's place, or its one try under the lock within that place"},
	"internal/dispatch/docs.versionTreeRendering": {ruleUnsearched,
		"a stored version's parse, rendered at the rungs it was written at: the version's blocks (VersionRenderingBlocks) and a test hook"},
	"internal/dispatch/docs.versionTreeMarkdown": {ruleUnsearched,
		"a stored version's parse rendered again: the text routes' version reads and the asks' kept text of a version"},
	"internal/dispatch/docs.readsAs": {ruleUnsearched,
		"a version another renderer stored, read back and rendered again at its own rungs (pmdoc.RenderingOf) to compare with the room's rendering"},
	"internal/dispatch/docs.closedVersionBlocks": {ruleUnsearched,
		"a closed issue's version blocks, from the version's parse"},
	"internal/dispatch/docs.renderFragmentMarkdown": {ruleUnsearched,
		"a live write's shadow, which compares one first-choice rendering of the room with the next"},
	"internal/dispatch/docs.carryVerdictOver": {ruleUnsearched,
		"approval carry: the approved version's parse rendered again at its own rungs to compare with its stored text"},
	"internal/dispatch/docs.renderSame": {ruleUnsearched,
		"approval carry: the two trees each case leaves, compared at their first choices"},
	"internal/dispatch/docs.rejectedInsert": {ruleUnsearched,
		"a suggestion's rejection asks only whether the renderer refuses the tree's shape"},
	"internal/dispatch/docs.newAskMarkdown": {ruleUnsearched,
		"an upload's ask check: each ask's fingerprint at its first choices, under one span budget"},
	"internal/dispatch/docs.blockMarkdown": {ruleUnsearched,
		"the decisions step's names of a pointer line and an ask's bytes, at first choices"},
	"internal/dispatch/decisionread.ownWords": {ruleUnsearched,
		"an ask's words for the decisions read, from its version's parse"},
	"internal/dispatch/docs.issueRestore.keptAcrossRenderers": {ruleUnsearched,
		"the decisions conversion: a decision cut from a version another renderer stored, read alone and rendered again (pmdoc.FragmentReadsAs)"},
	"internal/dispatch/refs.DecisionWords": {ruleUnsearched,
		"a decision's words, which a Keep sums, from its version's parse"},
	"internal/dispatch/api.blockContent": {ruleUnsearched,
		"results: a typed block's content from the parse of the document's rendering"},
	"internal/dispatch/api.checkWordsMemo.recordedCheckText": {ruleUnsearched,
		"results: a check's recorded words, from the parse of the Verification version the result names"},
	"internal/dispatch/api.stampChecksFromStoredVersion": {ruleUnsearched,
		"results: each check's digest, from the parse of the approved Verification version"},
	"internal/dispatch/api.nestedBlocks": {ruleUnsearched,
		"footnotes: a version's parse rendered again and compared with it byte for byte"},
	"internal/dispatch/api.readCutVersion": {ruleUnsearched,
		"changes: a stored version's parse with its ask blocks cut"},
	"internal/dispatch/api.storedMarkdown": {ruleUnsearched,
		"duplicates: a new spec's write parse, with no read-back, rendered at the rungs it was written at"},
	"internal/dispatch/refs.versionBlockOffsets": {ruleUnsearched,
		"references: a version's blocks for the block index, from the version's parse"},
	"internal/dispatch/refs.respelledBlocks": {ruleUnsearched,
		"references: a block cut from a version and read alone, rendered again (pmdoc.FragmentReadsAs)"},
	"internal/dispatch/graphcensus.placeVersion": {ruleUnsearched,
		"the graph census replay: a version's blocks, from the version's parse"},
	"internal/dispatch/docs.Service.spellWithin": {rulePlace,
		"a write with no run spells within a write place it takes, outside every lock"},
	"internal/dispatch/docs.spellRun.spellLocked": {rulePlace,
		"the request's or settlement's run spells within its place, before the lock, or once under a request's lock after its tries"},
	"internal/dispatch/docs.Service.admitPastTheBound": {ruleUnsearched,
		"a write whose rendering the byte bound refuses weighs the release before's bytes of its trees before and after (BaseBytes), which reads nothing back, to choose its next try's bound or take that release's refusal"},
	"internal/dispatch/docs.Service.seedInForm": {ruleUnsearched,
		"a seed whose rendering the byte bound refuses weighs the release before's bytes of its tree (BaseBytes), which reads nothing back, to spell it again within the bound or take that release's refusal"},
	"internal/dispatch/docs.writeSearches.render": {rulePlace,
		"a write's render of its tree with its offsets and layout (Spellings.Render), " + inWriteSearch},
	"internal/dispatch/docs.writeSearches.nearestLosses": {rulePlace,
		"the nodes a write's rendering leaves in their nearest spelling, which the write logs (Spellings.NearestLosses), " + inWriteSearch},
	"internal/dispatch/docs.writeSearches.lossyAsBaseBytes": {rulePlace,
		"an edit's judgement of its stored text with each node no markdown spells written as the release before wrote it (Spellings.LossyAsBaseBytes), " + inWriteSearch},
	"internal/dispatch/docs.writeSearches.refuseMisreadWrite": {rulePlace,
		"a write's refusal of a tree that reads back otherwise than the tree before it did (Spellings.RefuseMisreadWrite), " + inWriteSearch},
	"internal/dispatch/docs.writeSearches.newMisread": {rulePlace,
		"what a write's tree newly reads back as (Spellings.NewMisread), " + inWriteSearch},
	"internal/dispatch/docs.writeSearches.refuseMisreadStored": {rulePlace,
		"an edit's judgement of the text it stores, as an upload of that text is judged (Spellings.RefuseMisreadStored), " + inWriteSearch},
	"internal/dispatch/docs.writeSearches.readBackBlock": {rulePlace,
		"an edit's read-back of one block (Spellings.ReadBackBlock), " + inWriteSearch},
	"internal/dispatch/docs.writeSearches.agreeWithReadBack": {rulePlace,
		"a write's tree brought to what its markdown reads back as (Spellings.AgreeWithReadBack), " + inWriteSearch},
	"internal/dispatch/docs.writeSearches.parseWritten": {rulePlace,
		"a write's parse of the markdown it is given over the live tree, its rendering read back (Spellings.ParseWritten), " + inWriteSearch},
	"internal/dispatch/docs.writeSearches.parseWrittenAsReplacement": {rulePlace,
		"a replacement's parse, its rendering read back (Spellings.ParseWrittenAsReplacement), " + inWriteSearch},
	"internal/dispatch/docs.spellRun.spellMissed": {rulePlace,
		"between a run's tries, holding no lock, the run makes within its place what its try under the lock found missing: the tree's spelling, an edit's judgement in the release before's bytes (Spellings.LossyAsBaseBytes) and each search the memo lacked (Spellings.Fill)"},
	"internal/dispatch/docs.renderUnsearched": {ruleUnsearched,
		"the comparisons and weighings of ask blocks, roll windows and option lists, which are no write's stored spelling"},
	"internal/dispatch/docs.renderBlock": {ruleUnsearched,
		"a block's markdown for comparing two blocks or quoting a refusal, which is no write's stored spelling"},
	"internal/dispatch/docs.Service.versionRendering": {ruleUnsearched,
		"a version capture whose spelling failed answers its rendering with no search"},
	"internal/dispatch/docs.settlement.commitVersion": {ruleUnsearched,
		"a settlement that reuses the room's rendering, or defers its version, renders the versioned tree with no search for its offsets"},
	"internal/dispatch/docs.settlement.splicedSpelling": {ruleUnsearched,
		"a settlement splices its pre-lock spelling's layout with the blocks the room changed since, each read back at its first reading"},
	"internal/dispatch/docs.renderStoredFold": {ruleExempt,
		"the stored-order check, an operator's command (cmd/dispatch storedorder), renders the fold as the server stores it"},
	"internal/dispatch/docs.judgeRespelledVersions": {ruleUnsearched,
		"the stored-order check, an operator's command: each version another renderer wrote, read back and rendered again at its own rungs (pmdoc.RenderingOf)"},
	"cmd/dispatch-seed.renderVersion": {ruleExempt,
		"the seed tool writes a measurement data set's versions as a write stores them"},
	"going/eval.blockPlaces": {ruleExempt,
		"the command bar's eval program (cmd/going-eval) grades a try's store by the places a seeded document's blocks stand at, as the server's render records them"},
	"going/eval.seedWriter.writeDocumentVersion": {ruleExempt,
		"the command bar's eval program seeds its Dispatch, writing each document's first version as a write stores it"},
	"internal/dispatch/docs/docstest/newerversion.StoreNewerVersion": {ruleExempt,
		"a test fixture's version of a later build"},
	"internal/dispatch/docs/docstest.HistoryBelowDecodeCap": {ruleExempt,
		"a test fixture's history just under the decode cap, its versions parsed as uploads parse them"},
	"internal/dispatch/pmdoc/pmdoctest.FirstChoice": {ruleExempt,
		"a test fixture's first-choice rendering of a crafted document, the base of its work bound, by which it sizes the document near the byte bound; it reads nothing back"},
}

const inWriteSearch = "within the run's place before the lock or on a request's try under it after its tries, within a write place of its own with no run, and under a lock before then on the memo's lookup-only view, which searches nothing"
