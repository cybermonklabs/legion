//go:build !testhooks

package connwait

func (w *Wait) refusedForTest() bool { return false }
