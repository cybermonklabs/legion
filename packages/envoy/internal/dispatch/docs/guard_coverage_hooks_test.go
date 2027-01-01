//go:build testhooks

package docs

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"regexp"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

var guardedDocuments = []string{
	"# Title\n\nIntro with words.\n\n- one\n- two\n  - nested\n\nBetween.\n\n> Quoted.\n\n| h1 | h2 |\n| --- | --- |\n| r1 | s1 |\n| r2 | s2 |\n",
	"## Title\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\nAlpha.\n\n- gamma\n:::\n\nIntro with words.\n\n```\ncode line\n```\n\nBetween.[^n]\n\n[^n]: Noted.\n",
	"::::decision{#d1}\nWe ship.\n\n:::reading{#e1}\nAs Friday.\n:::\n::::\n\nIntro with words.\n\n1. one\n2. two\n\n# Title\n\n| h1 | h2 |\n| --- | --- |\n| r1 | s1 |\n",
}

func oneOf[T any](random *rand.Rand, from ...T) T { return from[random.IntN(len(from))] }

func generatedGuardedOperation(random *rand.Rand, ids, tables, texts []string) model.EditOp {
	block := func() string {
		if random.IntN(12) == 0 {
			return "gone"
		}
		return oneOf(random, ids...)
	}
	quote := func() string {
		if random.IntN(12) == 0 {
			return oneOf(random, "words", "- one", "1. one", "No such text.")
		}
		return oneOf(random, texts...)
	}
	anchored := func(op model.EditOp) model.EditOp {
		anchor := oneOf(random, "start", "end", "heading:Title", "block:"+block(), "block:"+block(), quote(), quote())
		if random.IntN(2) == 0 {
			op.Before = anchor
		} else {
			op.After = anchor
		}
		return op
	}
	switch random.IntN(8) {
	case 0, 1:
		return model.EditOp{Op: "replace", Find: quote(), With: oneOf(random,
			"", "Changed.", "Cited.[^late]", "One.\n\nTwo.", "- a\n- b", "Changed.\n\n[^late]: Defined later.",
			":::callout{#c1 kind=\"warning\" title=\"T\"}\nRewritten.\n:::", "[^late]: Defined later.")}
	case 2, 3:
		op := model.EditOp{Op: "insert", Markdown: oneOf(random,
			"", "Added.", "Cited.[^late]", "One.\n\nTwo.", "- a\n- b", "| r3 | s3 |",
			":::callout{kind=\"note\" title=\"N\"}\nInside.\n:::", "[^late]: Defined.")}
		if random.IntN(6) == 0 {
			op.Into = "block:" + block()
			return op
		}
		return anchored(op)
	case 4:
		if random.IntN(2) == 0 {
			return model.EditOp{Op: "delete", Find: quote()}
		}
		return model.EditOp{Op: "delete", Block: block()}
	case 5:
		return anchored(model.EditOp{Op: "move", Block: block()})
	case 6:
		return model.EditOp{Op: "retype", Block: block(), Type: oneOf(random, "callout", "requirement"), Attributes: model.EditAttributes{"kind": json.RawMessage(`"note"`)}}
	}
	table := block()
	if len(tables) > 0 && random.IntN(4) > 0 {
		table = oneOf(random, tables...)
	}
	return model.EditOp{Op: oneOf(random, "delete_row", "delete_column"), Block: table, Index: []byte(oneOf(random, "0", "1", "2", "9"))}
}

type guardedEdit struct {
	document string
	bare     int
	ops      []model.EditOp
	guard    model.EditPrecondition
}

func mintBlockIDs(prefix string) {
	minted := 0
	pmdoc.SetBlockIDGenerator(func() string {
		minted++
		return fmt.Sprintf("%s-%06d", prefix, minted)
	})
}

func (e guardedEdit) start(t *testing.T) *batchTree {
	t.Helper()
	mintBlockIDs("held")
	tree, err := parseInput(e.document)
	if err != nil {
		t.Fatal(err)
	}
	at := 0
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		if node.ID() != "" {
			if at == e.bare {
				node.Attrs.BlockID = pmdoc.Attr[string]{}
			}
			at++
		}
		return true
	})
	mintBlockIDs("new")
	return newBatchTree(tree)
}

func generateGuardedEdit(t *testing.T, seed uint64) (guardedEdit, *batchTree) {
	t.Helper()
	if seed == 0 {
		edit := guardedEdit{
			document: "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"T\"}\nAlpha.\n:::\n",
			bare:     -1,
			ops: []model.EditOp{
				{Op: "replace", Find: "Intro.", With: "Changed."},
				{Op: "replace", Find: "Alpha.", With: ":::callout{#c1 kind=\"warning\" title=\"T\"}\nRewritten.\n:::"},
			},
		}
		start := edit.start(t)
		for _, text := range []string{"Intro.", "Alpha."} {
			edit.guard.Blocks = append(edit.guard.Blocks, model.EditBlockPrecondition{ID: blockIDOfText(t, start.node, text), Token: "token"})
		}
		return edit, start
	}
	random := rand.New(rand.NewPCG(20261229, seed))
	edit := guardedEdit{document: oneOf(random, guardedDocuments...), bare: -1}
	if random.IntN(4) == 0 {
		edit.bare = random.IntN(12)
	}
	start := edit.start(t)
	var ids, tables, texts []string
	pmdoc.Walk(start.node, func(node *pmdoc.Node) bool {
		if id := node.ID(); id != "" {
			ids = append(ids, id)
			if node.Type == "table" {
				tables = append(tables, id)
			}
		}
		if node.Type == "paragraph" || node.Type == "heading" || node.Type == "code_block" {
			texts = append(texts, pmdoc.TextContent(node))
		}
		return true
	})
	for range 1 + random.IntN(3) {
		edit.ops = append(edit.ops, generatedGuardedOperation(random, ids, tables, texts))
	}
	named := ids
	switch random.IntN(3) {
	case 1:
		named = slices.DeleteFunc(slices.Clone(ids), func(string) bool { return random.IntN(3) == 0 })
	case 2:
		named = []string{"gone"}
	}
	for _, id := range named {
		edit.guard.Blocks = append(edit.guard.Blocks, model.EditBlockPrecondition{ID: id, Token: "token"})
	}
	return edit, start
}

type guardedAnswer struct {
	refusal            string
	removed, unguarded []model.EditBlockPrecondition
	tree               *pmdoc.Node
}

func (a guardedAnswer) equal(b guardedAnswer) bool {
	return a.refusal == b.refusal && slices.Equal(a.removed, b.removed) && slices.Equal(a.unguarded, b.unguarded) &&
		(a.tree == nil) == (b.tree == nil) && (a.tree == nil || a.tree.EqualWithBlockIDs(b.tree))
}

func (a guardedAnswer) String() string {
	if a.tree == nil {
		return fmt.Sprintf("the refusal %q, unguarded removals %v", a.refusal, a.removed)
	}
	tree, _ := a.tree.JSON()
	return fmt.Sprintf("unguarded blocks %v and the tree %s", a.unguarded, tree)
}

var mintedByTheRun = regexp.MustCompile(`new-\d{6}`)

func answerWithNumberedBlocks(batch editBatch, unguarded []model.EditBlockPrecondition, err error) guardedAnswer {
	numbers := map[string]string{}
	number := func(id string) string {
		if numbers[id] == "" {
			numbers[id] = fmt.Sprintf("new block %d", len(numbers)+1)
		}
		return numbers[id]
	}
	if err != nil {
		answer := guardedAnswer{refusal: mintedByTheRun.ReplaceAllStringFunc(fmt.Sprintf("%T: %v", err, err), number)}
		var failed *ErrPreconditionFailed
		if errors.As(err, &failed) {
			answer.removed = failed.Unguarded
		}
		return answer
	}
	pmdoc.Walk(batch.tree, func(node *pmdoc.Node) bool {
		if id := node.ID(); mintedByTheRun.MatchString(id) {
			node.Attrs.BlockID = pmdoc.Some(number(id))
		}
		return true
	})
	return guardedAnswer{unguarded: unguarded, tree: batch.tree}
}

//nolint:paralleltest // it sets the block ids that the whole process mints (pmdoc.SetBlockIDGenerator).
func TestOneRunCoversAGuardAsTwoRunsDoOnSeeds0To999(t *testing.T) {
	requireOneRunToCoverAGuardAsTwoRunsDo(t, 0, 1000)
}

//nolint:paralleltest // it sets the block ids that the whole process mints (pmdoc.SetBlockIDGenerator).
func TestOneRunCoversAGuardAsTwoRunsDoOnSeeds1000To1999(t *testing.T) {
	requireOneRunToCoverAGuardAsTwoRunsDo(t, 1000, 2000)
}

//nolint:paralleltest // it sets the block ids that the whole process mints (pmdoc.SetBlockIDGenerator).
func TestOneRunCoversAGuardAsTwoRunsDoOnSeeds2000To2999(t *testing.T) {
	requireOneRunToCoverAGuardAsTwoRunsDo(t, 2000, 3000)
}

//nolint:paralleltest // it sets the block ids that the whole process mints (pmdoc.SetBlockIDGenerator).
func TestOneRunCoversAGuardAsTwoRunsDoOnSeeds3000To3999(t *testing.T) {
	requireOneRunToCoverAGuardAsTwoRunsDo(t, 3000, 4000)
}

func requireOneRunToCoverAGuardAsTwoRunsDo(t *testing.T, first, past uint64) {
	t.Helper()
	testcleanup.Add(t, func() { pmdoc.SetBlockIDGenerator(nil) })
	stored, unguarded, refusedByTheGuard, refusedByBoth, served := 0, 0, 0, 0, 0
	for seed := first; seed < past; seed++ {
		edit, start := generateGuardedEdit(t, seed)
		before, err := nodeToken(start.node)
		if err != nil {
			t.Fatalf("seed %d: the start's token: %v", seed, err)
		}
		batch, ran := applyBatch(start, edit.ops, nil, before, notInTransaction)
		left, covered := requirePreconditionCoverage(start, edit.ops, edit.guard, before, notInTransaction)
		want := answerWithNumberedBlocks(batch, left, cmp.Or(ran, covered))
		got := answerWithNumberedBlocks(applyGuardedBatch(edit.start(t), edit.ops, edit.guard, nil, before, notInTransaction))
		if !got.equal(want) {
			t.Fatalf("seed %d: %+v under the guard %+v on %q without the id of block %d answers\n%v\nwant, as two runs answer,\n%v",
				seed, edit.ops, edit.guard.Blocks, edit.document, edit.bare, got, want)
		}
		if HasTableAnchorMutation(edit.ops) {
			for _, reads := range []string{"the same document", "another document"} {
				first := edit.start(t)
				prevalidated, err := (*Service)(nil).prevalidateOperations(t.Context(), "", first.node, edit.ops, edit.guard, notInTransaction)
				if err != nil {
					if ran == nil || !answerWithNumberedBlocks(editBatch{}, nil, err).equal(want) {
						t.Fatalf("seed %d: the first run of %+v answers %v, want %v", seed, edit.ops, err, want)
					}
					break
				}
				write := batchWrite{ops: edit.ops, precondition: &edit.guard, prevalidated: prevalidated, working: notInTransaction}
				if reads == "another document" {
					prevalidated.batch.beforeTree = &pmdoc.Node{Type: "doc"}
				}
				if got := answerWithNumberedBlocks(write.run(edit.start(t), before)); !got.equal(want) {
					t.Fatalf("seed %d: a write that reads %s after the first run of %+v under the guard %+v answers\n%v\nwant, as two runs answer,\n%v",
						seed, reads, edit.ops, edit.guard.Blocks, got, want)
				}
				served++
			}
		}
		switch {
		case ran == nil && covered == nil:
			stored++
			if len(want.unguarded) > 0 {
				unguarded++
			}
		case ran == nil:
			refusedByTheGuard++
		case covered != nil && covered.Error() != ran.Error():
			refusedByBoth++
		}
	}
	edits := int(past - first)
	t.Logf("%d edits: %d stored, %d of them with an unguarded block; %d refused by the guard alone, %d by the guard and otherwise by an operation; %d writes after a first run",
		edits, stored, unguarded, refusedByTheGuard, refusedByBoth, served)
	if served < edits/30 {
		t.Errorf("of the %d edits from seed %d on %d reached a write after a first run, want a thirtieth", edits, first, served)
	}
	if stored < edits/20 || first == 0 && unguarded == 0 || refusedByTheGuard < edits/20 || refusedByBoth < edits/20 {
		t.Errorf("of the %d edits from seed %d on %d are stored, %d of them with an unguarded block, %d are refused by the guard alone and %d by the guard and otherwise by an operation; want a twentieth of each, and from seed 0, the one edit written by hand, an unguarded block",
			edits, first, stored, unguarded, refusedByTheGuard, refusedByBoth)
	}
}

func TestAPreviewRefusesAGuardThatLeavesABlockOut(t *testing.T) {
	t.Parallel()
	service, artifactID := newTestService(t)
	seedServiceText(t, service, artifactID, "Intro.\n\nBody.\n")
	settleCurrentGeneration(t, service, artifactID)
	tree := liveTree(t, service, artifactID)
	token, err := nodeToken(tree.Children[0])
	if err != nil {
		t.Fatal(err)
	}
	guard := model.EditPrecondition{Blocks: []model.EditBlockPrecondition{{ID: tree.Children[0].ID(), Token: token}}}
	ops := []model.EditOp{{Op: "replace", Find: "Body.", With: "Changed."}}
	want := "blocks must include tokens for resolved blocks: " + blockIDOfText(t, tree, "Body.")

	_, applied := joinedApplyOps(service, artifactID, ops, editingSession, &guard)
	_, _, _, previewed := service.PreviewEdit(context.Background(), artifactID, ops, guard)

	for name, err := range map[string]error{"the edit": applied, "its preview": previewed} {
		var refusal *ErrInvalidPrecondition
		if !errors.As(err, &refusal) || refusal.Reason != want {
			t.Errorf("%s under a guard that names the other block alone = %v, want the reason %q", name, err, want)
		}
	}
}
