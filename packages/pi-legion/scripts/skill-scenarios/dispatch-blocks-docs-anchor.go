package docs

import (
	"errors"
	"fmt"

	"github.com/reearth/ygo/crdt"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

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
		_, err = markQuoteInTxn(txn, fragment, live, quote, occurrence, nil, mark)
	})
	if err != nil {
		return Anchored{}, joinedSchemaError(err, func() error { return nil })
	}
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

func SkillScenariosBlockPath(live *pmdoc.Node, blockID string) (model.BlockPath, error) {
	path, err := pmdoc.BlockPathOf(live, blockID)
	if err != nil {
		return model.BlockPath{}, err
	}
	return modelBlockPath(path), nil
}
