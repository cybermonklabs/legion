package docs

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// pmdocImport is the import path of the package whose renderer the callers below call.
const pmdocImport = "github.com/sjawhar/envoy/internal/dispatch/pmdoc"

// rendererEntry is how an entry point of pmdoc's renderer meets the rule that no search for
// spellings runs outside a place.
type rendererEntry int

const (
	// entryUnsearched runs no search: each block holding a candidate is written at its seed, its
	// first choice or as the release before wrote it (pmdoc.BaseBytes), and read back at most at
	// its first reading.
	entryUnsearched rendererEntry = iota
	// entryPlaced searches within the place its form names (pmdoc.Form.In), which its caller takes.
	entryPlaced
	// entrySearching searches with no place: a render of a tree holding a candidate, or a read-back
	// that renders one, spells it.
	entrySearching
)

// rendererEntries is every entry point of pmdoc's renderer, by the name a caller writes after the
// package or the receiver. A method shares its name with a function of another type only where its
// count of arguments tells them apart (rendererCall).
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

// spellingsSearches is each method of a write's memo (pmdoc.Spellings) that renders, reads back or
// fills a search the memo lacks, within the place of the form it is handed, by its count of
// arguments, which tells it apart from the function or method of another pmdoc type that shares its
// name.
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

// rendererCall is the entry point call names and whether it is one: a selector on pmdoc's package
// name, or a method of a pmdoc type, told by a name only pmdoc's types carry or by its count of
// arguments where another type shares the name (ValidDocument.Splice edits a tree and renders
// nothing). A method call is looked for only in a file that imports pmdoc or names a method only
// pmdoc's types carry. Form.Spell and the memo's searches (spellingsSearches) search within their
// form's place.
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

// rendererReference is a function of pmdoc's renderer named as a value rather than called (handed
// to another function to call), which calls it as its caller would.
func rendererReference(selector *ast.SelectorExpr, pmdocName string) (string, rendererEntry, bool) {
	ident, ok := selector.X.(*ast.Ident)
	if !ok || pmdocName == "" || ident.Name != pmdocName {
		return "", 0, false
	}
	entry, listed := rendererEntries[selector.Sel.Name]
	return "pmdoc." + selector.Sel.Name, entry, listed
}

// rendererCaller is one function of a non-test file that calls an entry point of pmdoc's renderer:
// its package directory and name, Recv.Name for a method, and the entry points it calls.
type rendererCaller struct {
	key     string
	entries map[string]rendererEntry
}

// rendererCallers lists every caller of pmdoc's renderer in the non-test Go files under root, in
// key order: each function declaration (its function literals included) that calls an entry point
// or names one as a value. pmdoc's own files are the renderer and are left out.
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

// funcKey is fn's name, Recv.Name for a method.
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

// callerRule is how a caller of pmdoc's renderer meets the rule that no search for spellings runs
// outside a place.
type callerRule int

const (
	// ruleUnsearched calls only the renders that run no search.
	ruleUnsearched callerRule = iota + 1
	// rulePlace spells within a place, outside every lock: it calls Form.Spell or a search of the
	// write's memo (spellingsSearches) with a form that names its place (pmdoc.Form.In), or hands
	// the spelling to a request's run (spellInRun), whose place it is.
	rulePlace
	// ruleExempt is no server code: the census, a seed tool, a test's fixture. The path-wide check
	// exempts the census and a test's own renders by name.
	ruleExempt
)

// rendererCallerRow is a caller's row of the table: its rule, and how it meets it in words the pull
// request body lists.
type rendererCallerRow struct {
	rule callerRule
	how  string
}

// rendererCallerProblems is each way callers break the table: a caller missing from it, a caller
// that calls an entry point that searches with no place where it is not exempt, a caller that
// spells within a place where its row says it searches nothing, and a row that names no caller.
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

// rendererCallerTable is every caller of pmdoc's renderer in packages/envoy's non-test files, by
// package directory and function, with how it meets the rule that no search for spellings runs
// outside a place (TestEveryCallerOfTheRendererMeetsTheSearchRule). A tree parsed from stored
// markdown carries the rung that markdown wrote each node at, which a render with no search writes
// again; a tree read from a room carries none.
var rendererCallerTable = map[string]rendererCallerRow{
	// A room's commit note, its load, a socket's admission and the reads.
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
	// Approval carry, rejection, ask checks and decisions.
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
	// Results, footnotes, changes, duplicates and references.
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
	// The write paths' spellings and searches.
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
	// No server request runs these.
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

// inWriteSearch is how a write's search through its memo meets the rule (writeSearches.search):
// within the run's place before the lock, or on a request's try under the lock after its tries;
// within a write place of its own where no run holds the write; and, under a lock before then, on
// the memo's lookup-only view, which searches nothing and leaves the search to the run's next try.
const inWriteSearch = "within the run's place before the lock or on a request's try under it after its tries, within a write place of its own with no run, and under a lock before then on the memo's lookup-only view, which searches nothing"
