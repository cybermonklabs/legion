//go:build !testhooks

package lanerepair

import "time"

type publisherHooks struct{}

func (*publisherHooks) aroundNow(now time.Time) time.Time { return now }
