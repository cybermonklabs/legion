//go:build !testhooks

package duty

import "time"

// WokenHooks is what a test hears of a WokenLoop; only the testhooks build has a hook to set.
type WokenHooks struct{}

func (WokenHooks) reportWait(<-chan struct{}, time.Time, bool) {}
