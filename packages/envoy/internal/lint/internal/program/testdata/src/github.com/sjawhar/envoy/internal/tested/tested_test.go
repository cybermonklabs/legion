package tested

import "testing"

// Everything here would change the summary were it a non-test file: a function holding an
// effect, a call of Save, a store into Hook, a method that makes Rows implement Store, and a call
// of an interface method.

func init() { Hook = planted }

func planted() { _ = "delete from doc_settlements_pending where id = $1" }

func (Rows) Save(id string) error {
	Save(id)
	return nil
}

func TestSave(t *testing.T) {
	var s Store = Rows{}
	_ = s.Save("x")
}
