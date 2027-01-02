//go:build !testhooks

package advisorystore

type ownerKeys struct{}

func (ownerKeys) rowOf(idx int, row *Row, _ string) (int, *Row) { return idx, row }

func (ownerKeys) note([]byte) {}

func (ownerKeys) grants(_ string, granted bool) bool { return granted }
