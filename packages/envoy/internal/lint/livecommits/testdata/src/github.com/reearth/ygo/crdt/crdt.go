// Package crdt stands in for ygo's document model: a document, its transactions and the applies of
// an encoded update. TransactContext takes its callbacks as a list, so a call can pass none.
package crdt

// Doc is a document.
type Doc struct{}

// Transaction is one transaction on a document.
type Transaction struct{}

// NewDoc makes an empty document.
func NewDoc() *Doc { return &Doc{} }

// Transact runs fn in a transaction that commits once fn returns.
func (d *Doc) Transact(fn func(*Transaction)) { fn(&Transaction{}) }

// TransactE runs fn in a transaction and returns its error.
func (d *Doc) TransactE(fn func(*Transaction) error) error { return fn(&Transaction{}) }

// TransactContext runs each of fns in a transaction.
func (d *Doc) TransactContext(fns ...func(*Transaction)) {
	for _, fn := range fns {
		fn(&Transaction{})
	}
}

// TransactContextE runs fn in a transaction and returns its error.
func (d *Doc) TransactContextE(fn func(*Transaction) error) error { return fn(&Transaction{}) }

// ApplyGuardedUpdateV1 restores the guarded structs of update.
func (d *Doc) ApplyGuardedUpdateV1(update []byte) error { return nil }

// ApplyUpdateV1 applies update to doc under origin.
func ApplyUpdateV1(doc *Doc, update []byte, origin any) error { return nil }

// ApplyUpdateV2 applies a V2 update to doc under origin.
func ApplyUpdateV2(doc *Doc, update []byte, origin any) error { return nil }

// EncodeStateAsUpdateV1 encodes doc's state.
func EncodeStateAsUpdateV1(doc *Doc, vector []byte) []byte { return nil }
