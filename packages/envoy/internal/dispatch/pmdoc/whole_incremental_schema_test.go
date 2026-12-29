package pmdoc

import "github.com/reearth/ygo/crdt"

func paritySchemaTransaction(doc *crdt.Doc, answer *parityAnswer, mint func() func() string, mid func(), work func(*crdt.Transaction, func() bool) error) error {
	injected := false
	_, _, err := UnderOneSchema(func(schema Schema) (struct{}, error) {
		*answer = parityAnswer{}
		SetBlockIDGenerator(mint())
		err := doc.TransactE(func(txn *crdt.Transaction) error {
			return work(txn, func() bool {
				if !injected {
					injected = true
					mid()
				}
				return schema != ServedSchema()
			})
		})
		return struct{}{}, err
	})
	return err
}
