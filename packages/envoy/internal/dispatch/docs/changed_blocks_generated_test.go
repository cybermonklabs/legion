package docs

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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

type questionGen struct{ batchGen }

func (g *questionGen) typedBlock(t *testing.T) *pmdoc.Node {
	t.Helper()
	markdown := g.one(
		":::ask{#%s urgency=\"med\" multiple=\"false\"}\n%s?\n\n- one: alpha\n- two: beta\n:::",
		":::ask{#%s urgency=\"low\" multiple=\"true\"}\n%s?\n:::",
		"::::ask{#%s urgency=\"med\" multiple=\"false\"}\n%s?\n\n- one: alpha\n\n:::reading{#"+g.one("r1", "r2", "r3")+"}\nalpha\n:::\n::::",
		":::decision{#%s}\n%s\n:::", "::::decision{#%s}\n%s\n\n:::reading{#"+g.one("r1", "r2", "r3")+"}\nbeta\n:::\n::::", ":::check{#%s}\n%s\n:::", ":::check{#%s}\n%s\n:::", ":::plan_task{#%s}\n%s\n:::", ":::plan_task{#%s}\n%s\n:::",
	)
	doc, err := pmdoc.ParseWithBlockIDs(fmt.Sprintf(markdown, g.one("q1", "q2", "q3", g.id(), g.id()), g.id())+"\n", g.id)
	if err != nil {
		t.Fatal(err)
	}
	g.change(doc)
	return doc.Children[0]
}

func (g *questionGen) document(t *testing.T) *pmdoc.Node {
	t.Helper()
	tree := g.batchGen.document(t)
	for range 2 + g.IntN(6) {
		block := g.typedBlock(t)
		if g.IntN(5) == 0 {
			block = &pmdoc.Node{Type: "blockquote", Children: []*pmdoc.Node{block}}
			block.SetID(g.id())
		}
		tree.Children = slices.Insert(tree.Children, g.IntN(len(tree.Children)+1), block)
	}
	return tree
}

func (g *questionGen) change(tree *pmdoc.Node) {
	const block = "dispatch://CORE-1/artifact/plan#b-"
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		set := func(name string, value any) {
			if node.Attrs.Block == nil {
				node.Attrs.Block = pmdoc.BlockValues{}
			}
			node.Attrs.Block[name] = value
		}
		if g.IntN(3) == 0 {
			return true
		}
		switch node.Type {
		case "ask":
			switch g.IntN(4) {
			case 0:
				set("urgency", g.one("low", "med", "high"))
			case 1:
				node.Children[0].Children = nil
			case 2:
				node.Children[0].Children = []*pmdoc.Node{{Type: "text", Text: "Which " + g.id() + "?"}}
			case 3:
				set("state", g.one("open", "answered"))
			}
		case "check":
			if g.IntN(2) == 0 {
				set("branches", g.one("main", "a..b", "b..c", " "))
			} else {
				set(g.one("ci_check", "ci_check", "ci_repo"), g.one("ci-ok", "build", "example/repository", "main"))
			}
		case "decision":
			set("from_ask", "dispatch://"+g.one("CORE-1", "CORE-2", "CORE-3")+"/ask/00000000-0000-4000-8000-00000000000"+g.one("1", "2"))
		case "plan_task":
			if g.IntN(2) == 0 {
				set("needs", []string{g.one(block+"q1", block+"q2", "dispatch://CORE-2/artifact/plan#b-q1")})
			} else {
				requirement := "dispatch://requirement/00000000-0000-4000-8000-00000000000" + g.one("1", "2")
				set("serves", []string{g.one(block+"q1", requirement, requirement)})
			}
		}
		return true
	})
}

func (g *questionGen) operation(tree *pmdoc.Node) model.EditOp {
	id := g.idOf(tree, g.one("ask", "ask", "check", "plan_task", "decision"))
	switch g.IntN(9) {
	case 0:
		return model.EditOp{Op: "delete", Block: id}
	case 1, 2:
		return model.EditOp{Op: "move", Block: id, After: g.one("start", "end", "block:"+g.idOf(tree, ""))}
	case 3, 4:
		op := model.EditOp{Op: "replace", Find: "absent", With: "Whose " + g.id()}
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.ID() == id && node.Type == "ask" {
				op.Find = cmp.Or(pmdoc.TextContent(node.Children[0]), op.Find)
			}
			return true
		})
		return op
	case 5:
		return model.EditOp{Op: "retype", Block: id, Type: "callout", Attributes: model.EditAttributes{"kind": json.RawMessage(`"note"`)}}
	default:
		return g.batchGen.operation(tree)
	}
}

func (g *questionGen) reworked(tree *pmdoc.Node) *pmdoc.Node {
	blocks := slices.Clone(tree.Children)
	for range g.IntN(4) {
		at := g.IntN(len(blocks))
		blocks[at] = blocks[at].Clone()
		g.change(blocks[at])
	}
	return pmdoc.WithBlockIDs(&pmdoc.Node{Type: "doc", Children: blocks})
}

type askedTx struct{ pgx.Tx }

func (askedTx) Query(_ context.Context, _ string, args ...any) (pgx.Rows, error) {
	return nil, fmt.Errorf("asked for %v", args)
}

func (askedTx) QueryRow(_ context.Context, _ string, args ...any) pgx.Row { return askedRow{args} }

type askedRow struct{ args []any }

func (r askedRow) Scan(...any) error { return fmt.Errorf("asked for the row of %v", r.args) }

func heldAsks(blocks []askBlock) []askBlock { return append([]askBlock(nil), blocks...) }

var checksOfAnEdit = []struct {
	name   string
	answer func(before, after *pmdoc.Node) any
}{
	{"droppedAskBlocks", func(before, after *pmdoc.Node) any { return droppedAskBlocks(before, after) }},
	{"addedAskBlocks", func(before, after *pmdoc.Node) any { return addedAskBlocks(before, after) }},
	{"rewordedAskBlocks", func(before, after *pmdoc.Node) any { return heldAsks(rewordedAskBlocks(before, after)) }},
	{"addedAskBlockIDs", func(before, after *pmdoc.Node) any {
		added, anew := addedAskBlockIDs(before, after)
		return [2]map[string]struct{}{added, anew}
	}},
	{"validateEditedAskBlocks", func(before, after *pmdoc.Node) any { return fmt.Sprint(validateEditedAskBlocks(before, after)) }},
	{"introducedCIChecks", func(before, after *pmdoc.Node) any { return introducedCIChecks(checkBlockNodes(after), before) }},
	{"refuseCheckBranches", func(before, after *pmdoc.Node) any {
		return fmt.Sprint(refuseCheckBranches(checkBlockNodes(after), before))
	}},
	{"CheckBlockPointers", func(before, after *pmdoc.Node) any {
		return fmt.Sprint(pmdoc.CheckBlockPointers(after, before, func(pointers []pmdoc.BlockPointer) (pmdoc.BlockWriting, map[string]pmdoc.BlockTarget, error) {
			return pmdoc.BlockWriting{}, nil, fmt.Errorf("asked for %+v", pointers)
		}))
	}},
	{"CheckRequirementNodes", func(before, after *pmdoc.Node) any {
		return fmt.Sprint(pmdoc.CheckRequirementNodes(after, before, func(ids []string) (string, map[string]bool, error) {
			return "", nil, fmt.Errorf("asked for %v", ids)
		}))
	}},
	{"CheckIssueTies", func(before, after *pmdoc.Node) any {
		return fmt.Sprint(pmdoc.CheckIssueTies(after, before, func() (string, error) { return "CORE-1", nil }))
	}},
	{"refuseReadingsWithoutAnswers", func(before, after *pmdoc.Node) any {
		return fmt.Sprint(refuseReadingsWithoutAnswers(context.Background(), askedTx{}, "document", after, before))
	}},
	{"refuseWrittenBlocks", func(before, after *pmdoc.Node) any {
		return fmt.Sprint(refuseWrittenBlocks(context.Background(), askedTx{}, "document", after, before, nil))
	}},
}

func outcomeOfTheWholeDocument(b editBatch, applied int) (EditOutcome, pmdoc.ValidDocument, error) {
	valid, err := pmdoc.ValidateDocument(b.tree, "EncodeTokenJSON")
	if err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, err
	}
	same, err := pmdoc.SameToken(b.beforeTree, b.tree)
	if err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, err
	}
	after, err := validToken(valid)
	if err != nil {
		return EditOutcome{}, pmdoc.ValidDocument{}, err
	}
	return EditOutcome{
		Applied:        applied,
		Changed:        !same,
		Unchanged:      b.unchanged,
		Token:          after,
		AddedAskBlocks: addedAskBlocks(b.beforeTree, b.tree),
		reworded:       rewordedAskBlocks(b.beforeTree, b.tree),
	}, valid, nil
}

func wholeDocumentHoldsAKeptAsk(tree *pmdoc.Node) bool {
	kept := false
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		kept = pmdoc.TypeWaitsOnPerson(node.Type) && holdsKeptAskAttribute(node)
		return !kept
	})
	return kept
}

func TestTheBlocksThatABatchChangedAnswerForTheWholeDocument(t *testing.T) {
	t.Parallel()
	done, nothing := map[string]int{}, map[string]string{}
	empty := &pmdoc.Node{Type: "doc"}
	for _, check := range checksOfAnEdit {
		nothing[check.name] = fmt.Sprintf("%+v", check.answer(empty, empty))
	}
	for seed := range uint64(2000) {
		requireChangedBlocksAnswer(t, seed, done, nothing)
	}
	t.Logf("the batches: %v", done)
	for _, drawn := range []string{
		"an id of a typed block twice", "delete of an ask", "move of an ask", "replace in an ask", "retype", "several operations", "fewer blocks than the document", "a kept ask", "distinct ids", "a question stamped",
	} {
		if done[drawn] < 40 {
			t.Errorf("%s: %d, too few to compare", drawn, done[drawn])
		}
	}
	for _, check := range checksOfAnEdit {
		if done[check.name] < 40 {
			t.Errorf("%s found something in %d batches, too few to compare", check.name, done[check.name])
		}
	}
}

func requireChangedBlocksAnswer(t *testing.T, seed uint64, done map[string]int, nothing map[string]string) {
	t.Helper()
	g := &questionGen{batchGen{Rand: rand.New(rand.NewPCG(20270102, seed))}}
	tree := g.document(t)
	stamped := tree.Clone()
	asks := stampAskBlockIDs(stamped)
	if pmdoc.BlockIDRepairCount(tree) == 0 && (len(asks) > 0 || !stamped.EqualWithBlockIDs(tree)) {
		t.Fatalf("seed %d: a document that needs no repair of an id got the ids %v", seed, asks)
	}
	if got := newBatchTree(tree.Clone()).stampAskBlockIDs(); !slices.EqualFunc(got, asks, func(a, b stampedAsk) bool { return a.previous == b.previous && a.copied == b.copied }) {
		t.Fatalf("seed %d: the start of a batch stamps the questions %v, want %v", seed, got, asks)
	}
	if len(asks) > 0 {
		done["a question stamped"]++
	}
	if g.IntN(3) == 0 {
		tree = stamped
		done["distinct ids"]++
	}
	ids, twice := map[string]bool{}, false
	pmdoc.WalkTypedBlocks(tree, func(block *pmdoc.Node) bool {
		twice = twice || ids[block.ID()]
		ids[block.ID()] = true
		return true
	})
	if twice {
		done["an id of a typed block twice"]++
	}
	typeOf := func(tree *pmdoc.Node, id string) (nodeType string) {
		pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
			if node.ID() == id {
				nodeType = node.Type
			}
			return nodeType == ""
		})
		return nodeType
	}
	var ops []model.EditOp
	batch := editBatch{tree: tree, beforeTree: tree, backs: blockReadBacks{}}
	for range 1 + g.IntN(4) {
		op := g.operation(batch.tree)
		next, err := runBatch(newBatchTree(tree), append(slices.Clone(ops), op), nil, blockReadBacks{}, notInTransaction)
		if err != nil {
			continue
		}
		switch on := typeOf(batch.tree, op.Block); {
		case op.Op == "retype":
			done["retype"]++
		case on == "ask":
			done[op.Op+" of an ask"]++
		case op.Op == "replace" && op.Find != "" && len(rewordedAskBlocks(batch.tree, next.tree)) > 0:
			done["replace in an ask"]++
		}
		ops, batch = append(ops, op), next
	}
	if len(ops) > 1 {
		done["several operations"]++
	}
	batch.tree = pmdoc.WithBlockIDs(pmdoc.SettleDerived(batch.beforeTree, batch.tree, batch.backs.edited(batch.beforeTree, batch.tree)))
	if g.IntN(2) == 0 {
		batch.tree = g.reworked(batch.tree)
	}

	described, _ := json.Marshal(ops)
	was, now := pmdoc.DifferingBlocks(batch.beforeTree, batch.tree)
	if len(now.Children) < len(batch.tree.Children) {
		done["fewer blocks than the document"]++
	}
	for _, check := range checksOfAnEdit {
		got, want := check.answer(was, now), check.answer(batch.beforeTree, batch.tree)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("seed %d: after %s %s answers %+v from the changed blocks, and from the whole document %+v\nbefore: %s\nafter: %s",
				seed, described, check.name, got, want, drawTree(batch.beforeTree), drawTree(batch.tree))
		}
		if fmt.Sprintf("%+v", want) != nothing[check.name] {
			done[check.name]++
		}
	}
	outcome, valid, err := batch.outcome(len(ops))
	want, wantValid, wantErr := outcomeOfTheWholeDocument(batch, len(ops))
	outcome.reworded, want.reworded = heldAsks(outcome.reworded), heldAsks(want.reworded)
	if fmt.Sprint(err) != fmt.Sprint(wantErr) || !reflect.DeepEqual(outcome, want) || valid.Node() != wantValid.Node() {
		t.Fatalf("seed %d: the outcome of %s is %+v (%v), and of the whole document %+v (%v)", seed, described, outcome, err, want, wantErr)
	}
	kept, err := keptAskBlocks(context.Background(), askedTx{}, "document", batch.tree)
	asked := kept != nil || err != nil
	if want := wholeDocumentHoldsAKeptAsk(batch.tree); asked != want {
		t.Fatalf("seed %d: the rows of the kept asks are asked for: %t (%v), want %t", seed, asked, err, want)
	}
	if asked {
		done["a kept ask"]++
	}
}
