package docs

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"math/rand/v2"
	"slices"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func wholePlacesOnFork(fork *crdt.Doc, within map[pmdoc.MarkRef][]pmdoc.Range) (pmdoc.ValidDocument, error) {
	if _, err := rewriteLiveWith(fork, func(live *pmdoc.Node) bool {
		kept, unmarked := pmdoc.KeepMarksWithin(live, within)
		*live = *kept
		return unmarked
	}, writeJudged, func(rewrite liveRewrite) error {
		return fork.TransactE(rewrite.uncounted, nil)
	}); err != nil {
		return pmdoc.ValidDocument{}, err
	}
	return treeOfUnshared(fork)
}

func TestTakingMarksOffAForkStoresAndAnswersWhatARewriteOfTheWholeDocumentDoes(t *testing.T) {
	t.Parallel()
	taken, torn := 0, 0
	for seed := range uint64(300) {
		g := &batchGen{Rand: rand.New(rand.NewPCG(20270101, seed))}
		tree := g.document(t)
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.Type == "text" && g.IntN(4) == 0 {
				attrs := pmdoc.RecordMarkAttrs{ID: pmdoc.Some(g.one("m4", "m5")), By: pmdoc.Some("user:alice")}
				node.Marks = append(node.Marks, pmdoc.Mark{Type: "proofComment", Attrs: pmdoc.MarkAttrs{Core: attrs}})
			}
			return true
		})
		stored := crdt.New(crdt.WithClientID(1))
		fragment := stored.GetXmlFragment(fragmentName)
		if err := stored.TransactE(func(txn *crdt.Transaction) error { return pmdoc.Update(txn, fragment, tree) }); err != nil {
			t.Fatalf("seed %d: store the document: %v", seed, err)
		}
		tornAt := g.IntN(len(tree.Children))
		if tree.Children[tornAt].Type != "paragraph" || g.IntN(2) == 0 {
			tornAt = -1
		} else {
			torn++
			stored.Transact(func(txn *crdt.Transaction) {
				second := crdt.NewYXmlText()
				second.Insert(nil, 0, "second", nil)
				fragment.Children()[tornAt].(*crdt.YXmlElement).InsertText(txn, 1, second)
			})
		}
		update := crdt.EncodeStateAsUpdateV1(stored, nil)
		fork := func() *crdt.Doc {
			doc := crdt.New(crdt.WithClientID(2))
			if err := crdt.ApplyUpdateV1(doc, update, nil); err != nil {
				t.Fatalf("seed %d: copy the document: %v", seed, err)
			}
			return doc
		}
		within := map[pmdoc.MarkRef][]pmdoc.Range{}
		for _, id := range []string{"m1", "m3", "m4", "m5"} {
			var ranges []pmdoc.Range
			for range g.IntN(3) {
				from := g.IntN(pmdoc.Size(tree))
				ranges = append(ranges, pmdoc.Range{From: from, To: from + 1 + g.IntN(60)})
			}
			slices.SortFunc(ranges, func(a, b pmdoc.Range) int { return a.From - b.From })
			within[pmdoc.MarkRef{Type: "proofComment", ID: id}] = ranges
		}

		whole, changed := fork(), fork()
		want, wantErr := wholePlacesOnFork(whole, within)
		before, err := treeOfUnshared(changed)
		if err != nil {
			t.Fatalf("seed %d: read the document: %v", seed, err)
		}
		stood := before.Node().Clone()
		service, op := &Service{}, &liveOperation{write: &liveWrite{}, fork: changed, logger: slog.New(slog.DiscardHandler)}
		got, err := service.keepMarksOnFork(op, before, within)
		if err != nil || wantErr != nil {
			t.Fatalf("seed %d: the marks are taken off with %v, and by a rewrite of the whole document with %v", seed, err, wantErr)
		}
		if !got.Node().EqualWithBlockIDs(want.Node()) {
			t.Fatalf("seed %d: the answer is %s\nand a read of the whole document %s", seed, drawTree(got.Node()), drawTree(want.Node()))
		}
		if !bytes.Equal(crdt.EncodeStateAsUpdateV1(changed, nil), crdt.EncodeStateAsUpdateV1(whole, nil)) {
			t.Fatalf("seed %d: the fork holds another update than after a rewrite of the whole document", seed)
		}
		if !before.Node().EqualWithBlockIDs(stood) {
			t.Fatalf("seed %d: the document before was changed", seed)
		}
		if read := readForkReads(service).read; read != 0 {
			t.Fatalf("seed %d: the whole fork was read %d times", seed, read)
		}
		if len(op.updates) == 0 {
			continue
		}
		taken++
		named := map[string]bool{}
		for index, block := range got.Node().Children {
			was := before.Node().Children[index]
			if block != was && index != tornAt && was.ID() != "" && !named[was.ID()] && block.EqualWithBlockIDs(was) {
				t.Fatalf("seed %d: block %d, whose marks stand, was read again", seed, index)
			}
			named[was.ID()] = true
		}
	}
	if taken < 100 || torn < 20 {
		t.Errorf("marks were taken off %d documents, and %d held a paragraph of two texts: too few to compare", taken, torn)
	}
}

func drawTree(tree *pmdoc.Node) string {
	drawn, _ := json.Marshal(tree)
	return string(drawn)
}
