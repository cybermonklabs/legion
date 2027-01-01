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

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

var blockIDCorpusKinds = []string{
	"copy-above", "copy-below", "copy-far", "copy-equal", "copy-with-a-difference",
	"split-start", "split-middle", "split-end", "split-by-blocks", "split-by-split-block",
	"move", "two-equal-edit-one", "two-equal-delete-one", "two-equal-copy-between",
	"delete-reinsert-typed", "delete-reinsert-ordinary", "list-item-copy", "list-item-move",
	"batch",
}

type blockIDCorpus struct {
	Cases []blockIDCorpusCase `json:"cases"`
}

type blockIDCorpusCase struct {
	Name    string              `json:"name"`
	Kinds   []string            `json:"kinds"`
	Change  string              `json:"change"`
	Only    string              `json:"only"`
	Before  blockIDCorpusDoc    `json:"before"`
	After   []blockIDCorpusWant `json:"after"`
	Browser []json.RawMessage   `json:"browser"`
	Go      []blockIDCorpusForm `json:"go"`
}

type blockIDCorpusDoc struct {
	Markdown string               `json:"markdown"`
	Blocks   []blockIDCorpusLabel `json:"blocks"`
}

type blockIDCorpusLabel struct {
	Path  []int  `json:"path"`
	Type  string `json:"type"`
	Text  string `json:"text"`
	Label string `json:"label"`
	ID    string `json:"id"`
}

func (label blockIDCorpusLabel) blockID() string {
	if label.ID != "" {
		return label.ID
	}
	return label.Label
}

type blockIDCorpusWant struct {
	Path []int  `json:"path"`
	Type string `json:"type"`
	Text string `json:"text"`
	ID   string `json:"id"`
}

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

func runBlockIDCorpusForm(t *testing.T, test blockIDCorpusCase, form blockIDCorpusForm) {
	t.Helper()
	service, artifactID := newTestService(t)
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

func blockIDCorpusLabelled(named map[string]string, id string) string {
	if label, taken := named[id]; taken {
		return label
	}
	return fmt.Sprintf("the minted id %q", id)
}

type blockAt struct {
	path []int
	node *pmdoc.Node
}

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

func trimmedBlockText(node *pmdoc.Node) string {
	return strings.TrimSpace(blockOwnText(node))
}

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
