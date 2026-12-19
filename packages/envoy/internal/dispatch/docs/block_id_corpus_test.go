package docs

//ci:reads packages/envoy/internal/dispatch/pmdoc/testdata/block-id-corpus.json readBlockIDCorpus

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// blockIDCorpusKinds are the kinds of change the spec's Design names for the shared corpus, each
// of which at least one case with a Go form stands for, as tests/block-id-corpus.test.ts holds
// them for the browser forms: a corpus that lost a kind on one side would still pass every case
// it kept, so the inventory is asserted before any case runs. The one-side cases name kinds of
// their own (an upload, a settlement, a paste), which are no part of this list.
var blockIDCorpusKinds = []string{
	"copy-above", "copy-below", "copy-far", "copy-equal", "copy-with-a-difference",
	"split-start", "split-middle", "split-end", "split-by-blocks", "split-by-split-block",
	"move", "two-equal-edit-one", "two-equal-delete-one", "two-equal-copy-between",
	"delete-reinsert-typed", "delete-reinsert-ordinary", "list-item-copy", "list-item-move",
	"batch",
}

// blockIDCorpus is the shared case file both sides read (pmdoc/testdata/block-id-corpus.json),
// whose "about" says what each field holds.
type blockIDCorpus struct {
	Cases []blockIDCorpusCase `json:"cases"`
}

type blockIDCorpusCase struct {
	Name   string   `json:"name"`
	Kinds  []string `json:"kinds"`
	Change string   `json:"change"`
	// Only names the side a one-side case runs on, and is empty for a case both sides run.
	Only   string              `json:"only"`
	Before blockIDCorpusDoc    `json:"before"`
	After  []blockIDCorpusWant `json:"after"`
	// Browser forms are the browser runner's to drive; this runner reads how many there are, so
	// that a case with forms on one side alone is one the file names as that side's own.
	Browser []json.RawMessage   `json:"browser"`
	Go      []blockIDCorpusForm `json:"go"`
}

// blockIDCorpusDoc is the document before the change: the markdown the Go runner seeds, and every
// block of it with the label that is its id.
type blockIDCorpusDoc struct {
	Markdown string               `json:"markdown"`
	Blocks   []blockIDCorpusLabel `json:"blocks"`
}

type blockIDCorpusLabel struct {
	Path  []int  `json:"path"`
	Type  string `json:"type"`
	Text  string `json:"text"`
	Label string `json:"label"`
	// ID is the id the block holds where that is not its label: two blocks of a case about a
	// repeat hold one id.
	ID string `json:"id"`
}

// blockID is the id the labelled block holds before the change.
func (label blockIDCorpusLabel) blockID() string {
	if label.ID != "" {
		return label.ID
	}
	return label.Label
}

// blockIDCorpusWant is one block of the document after the change: where it stands, what it
// holds, and the label whose id it keeps, or "new" for an id of its own.
type blockIDCorpusWant struct {
	Path []int  `json:"path"`
	Type string `json:"type"`
	Text string `json:"text"`
	ID   string `json:"id"`
}

// blockIDCorpusForm is one edit the Go side makes the case's change with: one ApplyOps batch, the
// accept of a suggestion, an upload, or the room's settlement alone.
type blockIDCorpusForm struct {
	Name        string         `json:"name"`
	Says        string         `json:"says"`
	Kind        string         `json:"kind"`
	Ops         []model.EditOp `json:"ops"`
	Quote       string         `json:"quote"`
	Occurrence  *int           `json:"occurrence"`
	ReplaceWith string         `json:"replace_with"`
	Markdown    string         `json:"markdown"`
}

// The shared corpus holds, for each change, the id every block holds after it, and this is the Go
// side running each of its Go forms: the document is seeded and each block given its label as its
// id, the form's edit is made through the document service, and the room's tree is read right
// after the write, before any settlement, and again after one. Both reads answer the case, since
// the write itself gives each block the id the rule names and the settlement finds nothing to
// repair. The browser runner reads the same file and runs the browser forms; neither side reads
// the other's output.
func TestTheSharedBlockIDCorpusKeepsEachIDOnTheBlockItsCaseNames(t *testing.T) {
	t.Parallel()
	corpus := readBlockIDCorpus(t)
	requireBlockIDCorpusInventory(t, corpus)
	forms := 0
	for _, test := range corpus.Cases {
		for _, form := range test.Go {
			t.Run(test.Name+"/"+form.Name, func(t *testing.T) {
				forms++
				runBlockIDCorpusForm(t, test, form)
			})
		}
	}
	want := 0
	for _, test := range corpus.Cases {
		want += len(test.Go)
	}
	if forms != want {
		t.Fatalf("the runner ran %d of the corpus's %d Go forms, want every one", forms, want)
	}
	t.Logf("the corpus holds %d cases; this side ran %d Go forms", len(corpus.Cases), forms)
}

// requireBlockIDCorpusInventory fails where no case with a Go form stands for a kind the spec's
// Design names, where a case names no kind, or where a case holds forms on one side alone without
// naming that side as its own.
func requireBlockIDCorpusInventory(t *testing.T, corpus blockIDCorpus) {
	t.Helper()
	if len(corpus.Cases) == 0 {
		t.Fatal("the shared corpus holds no case")
	}
	kinds := map[string]bool{}
	for _, test := range corpus.Cases {
		if len(test.Kinds) == 0 {
			t.Errorf("case %s names no kind of change", test.Name)
		}
		if len(test.Go) > 0 {
			for _, kind := range test.Kinds {
				kinds[kind] = true
			}
		}
		switch {
		case test.Only != "" && test.Only != "go" && test.Only != "browser":
			t.Errorf("case %s names the side %q, want go or browser", test.Name, test.Only)
		case len(test.Go) == 0 && test.Only != "browser":
			t.Errorf("case %s names no Go form, and the corpus does not name it a case of the browser alone", test.Name)
		case len(test.Browser) == 0 && test.Only != "go":
			t.Errorf("case %s names no browser form, and the corpus does not name it a case of Go alone", test.Name)
		case test.Only != "" && len(test.Go) > 0 && len(test.Browser) > 0:
			t.Errorf("case %s names forms on both sides and is named a case of %s alone", test.Name, test.Only)
		}
		for _, form := range test.Go {
			if form.Name == "" || form.Kind == "" {
				t.Errorf("case %s holds a Go form with no name or no kind: %+v", test.Name, form)
			}
		}
	}
	for _, kind := range blockIDCorpusKinds {
		if !kinds[kind] {
			t.Errorf("no case of the shared corpus with a Go form stands for the kind %q the spec's Design names", kind)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}

// runBlockIDCorpusForm seeds the case's document, gives each block its label as its id, makes the
// form's edit and reads the answer twice: right after the write, which is where an accept's carry
// shows, and after the settlement, which must find the same ids.
func runBlockIDCorpusForm(t *testing.T, test blockIDCorpusCase, form blockIDCorpusForm) {
	t.Helper()
	service, artifactID := newTestService(t)
	// No settlement runs while the write is read, so what the write itself wrote is what the
	// first read sees.
	service.settle = time.Hour
	seedServiceText(t, service, artifactID, test.Before.Markdown)
	labelBlockIDCorpusDocument(t, service, artifactID, test)
	actor := model.Actor{Kind: "user", ID: "alice"}
	switch form.Kind {
	case "ops":
		if _, err := joinedApplyOps(service, artifactID, form.Ops, actor, nil); err != nil {
			t.Fatalf("%s (%s): %v", test.Name, form.Says, err)
		}
	case "accept":
		spec := MarkSpec{Kind: MarkSuggestion, ID: "s1", By: model.Actor{Kind: "session", ID: "s1"}}
		if _, err := joinedMarkQuote(service, artifactID, spec, form.Quote, form.Occurrence); err != nil {
			t.Fatalf("%s: mark the suggestion on %q: %v", test.Name, form.Quote, err)
		}
		if err := joinedAcceptSuggestion(service, artifactID, "s1", form.ReplaceWith, actor); err != nil {
			t.Fatalf("%s (%s): %v", test.Name, form.Says, err)
		}
	case "upload":
		if _, err := joinedReplaceText(service, artifactID, form.Markdown, actor); err != nil {
			t.Fatalf("%s (%s): %v", test.Name, form.Says, err)
		}
	case "settle":
		settleCurrentGeneration(t, service, artifactID)
	default:
		t.Fatalf("case %s names the Go form kind %q, which this runner does not run", test.Name, form.Kind)
	}
	checkBlockIDCorpusAnswer(t, "right after the write", test, liveTree(t, service, artifactID))
	settleCurrentGeneration(t, service, artifactID)
	checkBlockIDCorpusAnswer(t, "after the settlement", test, liveTree(t, service, artifactID))
}

// labelBlockIDCorpusDocument gives every block of the seeded document the id its case names, as a
// browser's own edit writes ids, and fails where the seeded document is not the one the case's
// blocks describe.
func labelBlockIDCorpusDocument(t *testing.T, service *Service, artifactID string, test blockIDCorpusCase) {
	t.Helper()
	var broke []string
	editLiveTree(t, service, artifactID, func(tree *pmdoc.Node) *pmdoc.Node {
		seeded := blocksInDocumentOrder(tree)
		if len(seeded) != len(test.Before.Blocks) {
			broke = append(broke, fmt.Sprintf("the seeded document holds %s, and the case names %d blocks",
				blockShapes(seeded), len(test.Before.Blocks)))
			return tree
		}
		for index, label := range test.Before.Blocks {
			block := seeded[index]
			if !slices.Equal(block.path, label.Path) || block.node.Type != label.Type ||
				trimmedBlockText(block.node) != strings.TrimSpace(label.Text) {
				broke = append(broke, fmt.Sprintf("block %d of the seeded document is %v %s %q, and the case names %v %s %q",
					index, block.path, block.node.Type, trimmedBlockText(block.node), label.Path, label.Type, label.Text))
				continue
			}
			block.node.SetID(label.blockID())
		}
		return tree
	})
	if len(broke) > 0 {
		t.Fatalf("case %s seeds %q, which is not the document it describes:\n%s",
			test.Name, test.Before.Markdown, strings.Join(broke, "\n"))
	}
}

// checkBlockIDCorpusAnswer holds the document against the case's answer: the same blocks, in the
// same places, with the same text, each under the id the case names - the id of the block whose
// label it keeps, or an id of its own that no other block of the document holds and that is no
// label's. A block of the document the case does not name fails it.
func checkBlockIDCorpusAnswer(t *testing.T, when string, test blockIDCorpusCase, tree *pmdoc.Node) {
	t.Helper()
	labelled, named := map[string]string{}, map[string]string{}
	for _, label := range test.Before.Blocks {
		labelled[label.Label] = label.blockID()
		named[label.blockID()] = label.Label
	}
	blocks := blocksInDocumentOrder(tree)
	if len(blocks) != len(test.After) {
		t.Fatalf("%s the document holds %s, and the case names %d blocks", when, blockShapes(blocks), len(test.After))
	}
	held := map[string]int{}
	for index, want := range test.After {
		block := blocks[index]
		if !slices.Equal(block.path, want.Path) || block.node.Type != want.Type ||
			trimmedBlockText(block.node) != strings.TrimSpace(want.Text) {
			t.Fatalf("%s block %d of the document is %v %s %q, and the case names %v %s %q",
				when, index, block.path, block.node.Type, trimmedBlockText(block.node), want.Path, want.Type, want.Text)
		}
		id := block.node.ID()
		if id == "" {
			t.Fatalf("%s block %d of the document, %v %s %q, holds no id", when, index, block.path, block.node.Type, trimmedBlockText(block.node))
		}
		if first, repeated := held[id]; repeated {
			t.Fatalf("%s blocks %d and %d of the document both hold the id %q, want each block under an id of its own",
				when, first, index, blockIDCorpusLabelled(named, id))
		}
		held[id] = index
		if want.ID == "new" {
			if label, taken := named[id]; taken {
				t.Fatalf("%s block %d of the document, %q, holds %s, and the case gives it an id of its own",
					when, index, trimmedBlockText(block.node), label)
			}
			continue
		}
		keeps, names := labelled[want.ID]
		if !names {
			t.Fatalf("case %s names no block %q, which its answer gives block %d", test.Name, want.ID, index)
		}
		if id != keeps {
			t.Fatalf("%s block %d of the document, %q, holds %s, and the case keeps %s on it",
				when, index, trimmedBlockText(block.node), blockIDCorpusLabelled(named, id), want.ID)
		}
	}
}

// blockIDCorpusLabelled names an id by the label the case gave it, so a failure reads in the
// case's own names, and by the id itself where no label names it.
func blockIDCorpusLabelled(named map[string]string, id string) string {
	if label, taken := named[id]; taken {
		return label
	}
	return fmt.Sprintf("the minted id %q", id)
}

// blockAt is one block of a document with the path that addresses it: the index of
// each node from the document's own children down, as the case file writes a path.
type blockAt struct {
	path []int
	node *pmdoc.Node
}

// blocksInDocumentOrder lists every block of tree in document order: every node but the document
// and the inline ones, which are the nodes an id stands on (pmdoc.EnsureBlockIDs).
func blocksInDocumentOrder(tree *pmdoc.Node) []blockAt {
	var blocks []blockAt
	var descend func(node *pmdoc.Node, path []int)
	descend = func(node *pmdoc.Node, path []int) {
		for index, child := range node.Children {
			if child.Type == "text" || isInlineLeaf(child) {
				continue
			}
			at := append(append(make([]int, 0, len(path)+1), path...), index)
			blocks = append(blocks, blockAt{path: at, node: child})
			descend(child, at)
		}
	}
	descend(tree, nil)
	return blocks
}

// trimmedBlockText is a block's own text (blockOwnText) with the whitespace at its ends trimmed:
// a browser split keeps the space at the split and a Go replace trims it, and the two sides make
// the same blocks otherwise, so the corpus holds both sides to the trimmed text. A block holding
// blocks has no text of its own.
func trimmedBlockText(node *pmdoc.Node) string {
	return strings.TrimSpace(blockOwnText(node))
}

// blockShapes says what a document holds, for a failure that found other blocks than the
// case names.
func blockShapes(blocks []blockAt) string {
	shapes := make([]string, 0, len(blocks))
	for _, block := range blocks {
		shapes = append(shapes, fmt.Sprintf("%v %s %q", block.path, block.node.Type, trimmedBlockText(block.node)))
	}
	return fmt.Sprintf("%d blocks [%s]", len(blocks), strings.Join(shapes, ", "))
}

func readBlockIDCorpus(t *testing.T) blockIDCorpus {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "pmdoc", "testdata", "block-id-corpus.json"))
	if err != nil {
		t.Fatalf("read the shared block-id corpus: %v", err)
	}
	var corpus blockIDCorpus
	if err := json.Unmarshal(raw, &corpus); err != nil {
		t.Fatalf("decode the shared block-id corpus: %v", err)
	}
	return corpus
}
