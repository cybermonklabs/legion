package docs

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// tokenCorpusSpecs lists the directory's markdown files in sorted file-name order.
func tokenCorpusSpecs(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, entry := range entries {
		if entry.Type().IsRegular() && strings.HasSuffix(entry.Name(), ".md") {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// tokenCorpusDoc parses markdown into the document a room would hold: block ids renamed in
// pre-order so every run mints the same ones, anchor marks on every fifth text node so the
// tokens cover marks, written through encodeDocumentTree and applied into a fresh document as a
// load applies the stored update. A panic in any step is returned as its error.
func tokenCorpusDoc(markdown string) (doc *crdt.Doc, err error) {
	defer func() {
		if recovered := recover(); recovered != nil {
			doc, err = nil, fmt.Errorf("panic: %v", recovered)
		}
	}()
	tree, err := pmdoc.Parse(markdown)
	if err != nil {
		return nil, err
	}
	pmdoc.EnsureBlockIDs(tree)
	blockIDs := 0
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if id := node.ID(); id != "" {
			blockIDs++
			node.Attrs.BlockID = pmdoc.Some("b-" + strconv.Itoa(blockIDs))
		}
		return true
	})
	tokenCorpusMark(tree, nil, new(int))
	update, err := encodeDocumentTree(tree)
	if err != nil {
		return nil, err
	}
	doc = crdt.New()
	if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
		return nil, err
	}
	return doc, nil
}

// tokenCorpusMark gives every fifth text node under node, counted in pre-order by texts, a comment
// mark as MarkQuote writes one, with the time a stored comment carries, and an authorship mark
// unless the text is code, keeping the rule simple. Only the parent's subtree is validated: the
// parsed tree is valid, and a text node's marks are judged only by the node and its parent, so a
// node whose marks the parent refuses goes without them.
func tokenCorpusMark(node, parent *pmdoc.Node, texts *int) {
	if node.Type == "text" {
		*texts++
		if *texts%5 != 0 || parent == nil {
			return
		}
		n := *texts / 5
		kept := node.Marks
		marks := append([]pmdoc.Mark(nil), node.Marks...)
		mark, err := readYjsMark("proofComment", map[string]any{
			"id": "c-" + strconv.Itoa(n), "by": "user:corpus", "at": int64(1700000000 + n),
		})
		if err != nil {
			panic(err) // tokenCorpusDoc returns a fixture construction error as its own.
		}
		marks = append(marks, mark)
		if parent.Type != "code_block" {
			marks = append(marks, pmdoc.Mark{Type: "proofAuthored", Attrs: pmdoc.MarkAttrs{
				Core: pmdoc.RecordMarkAttrs{By: pmdoc.Some("ai:corpus")},
			}})
		}
		node.Marks = marks
		if parent.Validate() != nil {
			node.Marks = kept
		}
		return
	}
	for _, child := range node.Children {
		tokenCorpusMark(child, node, texts)
	}
}

// BenchmarkTokenCorpusLargest measures buildDocumentRead on the largest markdown spec of the
// directory DISPATCH_TOKEN_CORPUS names, its tree read outside the timer.
func BenchmarkTokenCorpusLargest(b *testing.B) {
	dir := os.Getenv("DISPATCH_TOKEN_CORPUS")
	if dir == "" {
		b.Skip("DISPATCH_TOKEN_CORPUS unset; set it to a directory of markdown specs to benchmark the largest")
	}
	names, err := tokenCorpusSpecs(dir)
	if err != nil {
		b.Fatal(err)
	}
	var largest string
	var largestSize int64 = -1
	for _, name := range names {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil {
			b.Fatal(err)
		}
		if info.Size() > largestSize {
			largest, largestSize = name, info.Size()
		}
	}
	if largest == "" {
		b.Skip("no markdown specs in DISPATCH_TOKEN_CORPUS")
	}
	source, err := os.ReadFile(filepath.Join(dir, largest))
	if err != nil {
		b.Fatal(err)
	}
	doc, err := tokenCorpusDoc(string(source))
	if err != nil {
		b.Fatalf("%s: %v", largest, err)
	}
	tree, err := treeOf(doc)
	if err != nil {
		b.Fatalf("%s: %v", largest, err)
	}
	b.Logf("largest spec: %s, %d bytes", largest, len(source))
	b.SetBytes(int64(len(source)))
	b.ReportAllocs()
	for b.Loop() {
		valid, err := pmdoc.ValidateDocument(tree, "BlockPathsAndTableRows")
		if err != nil {
			b.Fatal(err)
		}
		if _, err := buildDocumentRead("corpus", DocumentStamp{}, valid, func() (*layoutRendering, error) { return versionTreeRendering(valid) }); err != nil {
			b.Fatal(err)
		}
	}
}
