//go:build testhooks

package pmdoc

import (
	"sync"

	"github.com/reearth/ygo/crdt"
)

var watchedWrites sync.Map

// BeforeChanges calls before with 0, 1, 2 and so on ahead of each change that a write of this package
// makes to txn's document, until stop. A panic of before leaves the document between two changes.
func BeforeChanges(txn *crdt.Transaction, before func(change int)) (stop func()) {
	change := 0
	watchedWrites.Store(txn, func() {
		at := change
		change++
		before(at)
	})
	return func() { watchedWrites.Delete(txn) }
}

func beforeChange(txn *crdt.Transaction) {
	if before, watched := watchedWrites.Load(txn); watched {
		before.(func())()
	}
}
