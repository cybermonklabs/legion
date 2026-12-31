//go:build testhooks

package duty

import "time"

// WokenHooks is what a test hears of a WokenLoop, each hook called on the loop's own goroutine,
// which waits for it.
//
// Waiting is told each time the loop is about to wait: at is the moment its one timer is armed
// for, with ok true; or the zero time with ok false for a rest, in which nothing is owed or due, so
// the loop holds no timer and waits for a wake alone. A rest that a waiting wake ends at once is not
// reported, so only a wake sent after the report ends a rest it reports.
//
// Idle is called at each rest, before Waiting, whether or not a wake already waits.
type WokenHooks struct {
	Waiting func(at time.Time, ok bool)
	Idle    func()
}

func (h WokenHooks) reportWait(wake <-chan struct{}, at time.Time, ok bool) {
	if !ok && h.Idle != nil {
		h.Idle()
	}
	if h.Waiting != nil && (ok || len(wake) == 0) {
		h.Waiting(at, ok)
	}
}
