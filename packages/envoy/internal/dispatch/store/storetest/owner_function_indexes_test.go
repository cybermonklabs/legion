//go:build testhooks

package storetest

import "testing"

func TestEveryRequestOwnerFunctionFindsItsRowsByIndex(t *testing.T) {
	t.Parallel()
	database := Open(t)
	changeState(t, database, laterTablesClosed()...)
	ProveOwnerFunctionIndexes(t, database)
}
