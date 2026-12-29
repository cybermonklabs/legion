package specquery

import "testing"

func WithoutHeadLock(t testing.TB) {
	t.Helper()
	held := headLock
	headLock = ""
	t.Cleanup(func() { headLock = held })
}
