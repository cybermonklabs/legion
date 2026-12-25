// Package crdt stands in for ygo's crdt package outside the module: a document whose TransactE
// answers the error of the function it is given, as program's callbackErrors reads it.
package crdt

// Transaction is a document's transaction.
type Transaction struct{}

// Doc is a document.
type Doc struct{}

// TransactE runs fn and answers its error.
func (d *Doc) TransactE(fn func(*Transaction) error, origin ...any) error {
	return fn(&Transaction{})
}
