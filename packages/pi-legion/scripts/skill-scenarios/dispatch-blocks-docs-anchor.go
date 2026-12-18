// This file is the skill-scenario rig's, not Dispatch's: dispatch-blocks.ts adds it to the docs
// package beside either form of the docs glue. SkillScenariosAnchor follows MarkQuote on a fork
// of the held tree, without the database, room, margin record or anchor-text growth check, and
// writes the mark through the anchor glue's form (skillScenariosMarkQuote); SkillScenariosBlockPath
// is BlockPath's step over a tree it holds, without readDocument's read of the room or the store.
package docs

import (
	"errors"
	"fmt"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// SkillScenariosAnchor writes mark over quote on an in-memory fork of live and reads back the
// covered text and containing block, as MarkQuote does. The fork setup is the one pmdoc's
// TestFindMarkSpansTextblocks uses; its copy of live goes through the fork-copy glue
// (pmdoc.SkillScenariosForkCopy), whose form the checkout's pmdoc package chooses. Both docs glue
// forms' commits declare the other calls alike.
func SkillScenariosAnchor(live *pmdoc.Node, mark MarkSpec, quote string, occurrence *int) (Anchored, error) {
	fork := crdt.New()
	fragment := fork.GetXmlFragment(fragmentName)
	var err error
	fork.Transact(func(txn *crdt.Transaction) {
		err = pmdoc.SkillScenariosForkCopy(txn, fragment, live)
	})
	if err != nil {
		return Anchored{}, err
	}
	fork.Transact(func(txn *crdt.Transaction) {
		err = skillScenariosMarkQuote(txn, fragment, live, quote, occurrence, mark)
	})
	if err != nil {
		return Anchored{}, joinedSchemaError(err, func() error { return nil })
	}
	// readForkTree reads treeOfUnshared and counts the service's read. This fork has no service.
	tree, err := treeOfUnshared(fork)
	if err != nil {
		return Anchored{}, joinedSchemaError(err, func() error { return nil })
	}
	anchored, err := readAnchored(tree.Node(), mark.Kind, mark.ID)
	if errors.Is(err, ErrAnchorMissing) {
		return Anchored{}, fmt.Errorf("%w: written mark %q is missing", ErrDocSchema, mark.ID)
	}
	return anchored, err
}

// SkillScenariosBlockPath is where the block carrying blockID stands in live, as BlockPath answers
// it from the tree readDocument gives: pmdoc.BlockPathOf, then modelBlockPath. Its error is
// pmdoc.ErrTargetNotFound where no block of live carries blockID. Both docs glue forms' commits
// declare these calls alike.
func SkillScenariosBlockPath(live *pmdoc.Node, blockID string) (model.BlockPath, error) {
	path, err := pmdoc.BlockPathOf(live, blockID)
	if err != nil {
		return model.BlockPath{}, err
	}
	return modelBlockPath(path), nil
}
