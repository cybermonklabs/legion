//go:build testhooks

package lanerepair

import "time"

type publisherHooks struct {
	Now func() time.Time
}

func (h *publisherHooks) aroundNow(now time.Time) time.Time {
	if h.Now == nil {
		return now
	}
	return h.Now()
}
