package storetest

import "testing"

func TestEveryRequestOwnerFunctionFindsItsRowsByIndex(t *testing.T) {
	t.Parallel()
	ProveOwnerFunctionIndexes(t, Open(t))
}
