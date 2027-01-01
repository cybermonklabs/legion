package docs

import (
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// ErrPreconditionMissing refuses an edit under model.RemovalNeedsToken that carries no token and has an
// operation that removes text it does not quote. DocumentOnly is a sentence that says why only the
// document's token lets the edit through, and is empty where the tokens of its blocks let it through too.
type ErrPreconditionMissing struct {
	opIndex
	DocumentOnly string
	removal      unquotedRemoval
}

func (e *ErrPreconditionMissing) Error() string {
	return e.prefix() + e.removal.removes + ", so it needs the token of a read. Nothing was written."
}

func namingFittingTokens(refused error, start *pmdoc.Node, ops []model.EditOp, working stillWorking) error {
	var missing *ErrPreconditionMissing
	if errors.As(refused, &missing) {
		if err := missing.nameFittingTokens(start, ops, working); err != nil {
			return err
		}
	}
	return refused
}

func (e *ErrPreconditionMissing) nameFittingTokens(start *pmdoc.Node, ops []model.EditOp, working stillWorking) error {
	_, listed, err := documentBlocks(start)
	if err != nil {
		return err
	}
	if !slices.ContainsFunc(listed, func(block model.ArtifactBlock) bool { return block.ID == e.removal.block }) {
		e.DocumentOnly = e.removal.holder + " has no token of its own."
		return nil
	}
	every := model.EditPrecondition{Blocks: make([]model.EditBlockPrecondition, len(listed))}
	for index, block := range listed {
		every.Blocks[index] = model.EditBlockPrecondition{ID: block.ID, Token: block.Token}
	}
	_, err = requirePreconditionCoverage(newBatchTree(start), ops, every, "", working)
	var uncovered *ErrInvalidPrecondition
	var unguarded *ErrPreconditionFailed
	if errors.As(err, &uncovered) || errors.As(err, &unguarded) {
		e.DocumentOnly = "Block tokens do not fit this edit: an operation of it, such as an insert at the end, names no block that a read gives a token for."
		return nil
	}
	return err
}

type unquotedRemoval struct {
	removes, block, holder string
}

func removalFrom(block, removes string) unquotedRemoval {
	return unquotedRemoval{removes: fmt.Sprintf(removes, block), block: block, holder: fmt.Sprintf("Block %q", block)}
}

func alwaysRemoves(removes string) func(*batchTree, model.EditOp) (unquotedRemoval, bool) {
	return func(_ *batchTree, op model.EditOp) (unquotedRemoval, bool) {
		return removalFrom(op.Block, removes), true
	}
}

var unquotedRemovals = map[string]func(tree *batchTree, op model.EditOp) (removal unquotedRemoval, removes bool){
	"delete": func(tree *batchTree, op model.EditOp) (unquotedRemoval, bool) {
		target, err := resolveDelete(tree, op)
		if err != nil || target.block == "" {
			return unquotedRemoval{}, false
		}
		if op.Block == "" {
			return unquotedRemoval{
				removes: fmt.Sprintf("a delete that picks the list item %q by its marker removes the whole item, with all that it holds", op.Find),
				block:   target.block, holder: "A list item",
			}, true
		}
		return removalFrom(target.block, "a delete of block %q removes all that the block holds"), true
	},
	"delete_row":    alwaysRemoves("a delete_row of block %q removes a whole row of the table"),
	"delete_column": alwaysRemoves("a delete_column of block %q removes a whole column of the table"),
	"retype": func(tree *batchTree, op model.EditOp) (unquotedRemoval, bool) {
		typed := false
		pmdoc.Walk(tree.node, func(node *pmdoc.Node) bool {
			typed = typed || node.ID() == op.Block && pmdoc.IsTypedBlock(node.Type)
			return !typed
		})
		return removalFrom(op.Block, "a retype of block %q removes each attribute that it does not carry"), typed
	},
	"replace": func(tree *batchTree, op model.EditOp) (unquotedRemoval, bool) {
		r, at, _, byMarker, err := findEditQuote(tree, op)
		if err != nil {
			return unquotedRemoval{}, false
		}
		typed, err := rewrittenTypedBlock(tree, at, r, op, byMarker)
		if err != nil || typed == nil {
			return unquotedRemoval{}, false
		}
		return removalFrom(typed.ID(), "a replace that rewrites block %q around its quote removes the attributes that the block has now"), true
	},
}

// RemovesByBlock reports whether an operation names the block that it removes text from, which
// model.RemovalNeedsToken can refuse without a token.
func RemovesByBlock(ops []model.EditOp) bool {
	return slices.ContainsFunc(ops, func(op model.EditOp) bool {
		_, removes := unquotedRemovals[op.Op]
		return removes && op.Block != ""
	})
}

func refuseUnquotedRemoval(tree *batchTree, op model.EditOp) error {
	removalOf, can := unquotedRemovals[op.Op]
	if !can {
		return nil
	}
	removal, removes := removalOf(tree, op)
	if !removes {
		return nil
	}
	return &ErrPreconditionMissing{removal: removal}
}
