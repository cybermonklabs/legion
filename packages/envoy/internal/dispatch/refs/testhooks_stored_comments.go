//go:build testhooks

package refs

func StoredCommentsForTest(address, idsExpr, param string) (with, columns, predicate string) {
	with, _, columns, predicate = visibleStoredRows("comment", address, idsExpr, param)
	return with, columns, predicate
}
