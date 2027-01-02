//go:build testhooks

package model

// FenceHooks is a test's part of a Fence. OnAnswered runs once the listener has answered the relay's
// send and before any write that records the answer, and never for a relay that settles with no send:
// a deleted post, a mention an edit removed, an attempt another sender finished.
type FenceHooks struct {
	OnAnswered func()
}

// RunAfterAnswered runs OnAnswered, where it is set.
func (h FenceHooks) RunAfterAnswered() {
	if h.OnAnswered != nil {
		h.OnAnswered()
	}
}
