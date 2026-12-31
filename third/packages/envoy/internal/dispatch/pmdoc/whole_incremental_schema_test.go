package pmdoc

import (
	"context"

	"github.com/reearth/ygo/crdt"
)

func paritySchemaTransaction(doc **crdt.Doc, answer *parityAnswer, mint func() func() string, mid func(), edit func(*crdt.Transaction, *crdt.YXmlFragment) (keep bool, err error)) (kept bool, err error) {
	injected := false
	made, _, err := UnderOneSchema(context.Background(), func(Schema) (*crdt.Doc, error) {
		*answer = parityAnswer{}
		SetBlockIDGenerator(mint())
		edited := crdt.New(crdt.WithClientID((*doc).ClientID()))
		if err := crdt.ApplyUpdateV1(edited, crdt.EncodeStateAsUpdateV1(*doc, nil), nil); err != nil {
			return nil, err
		}
		keep, fragment := false, edited.GetXmlFragment("prosemirror")
		edited.Transact(func(txn *crdt.Transaction) {
			var refusal error
			if keep, refusal = edit(txn, fragment); refusal != nil {
				keep, answer.refusal = false, parityError(refusal)
			}
		})
		if !injected {
			injected = true
			mid()
		}
		if !keep {
			edited.Destroy()
			return nil, nil
		}
		return edited, nil
	})
	if err != nil || made == nil {
		return false, err
	}
	(*doc).Destroy()
	*doc = made
	return true, nil
}
