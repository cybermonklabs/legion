//go:build nogo_test_tagged

package docs

func assignedToItself(n int) int {
	n = n
	return n
}
