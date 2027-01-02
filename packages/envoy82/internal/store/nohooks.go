//go:build !testhooks

package store

type markerCollectorHooks struct{}

func (markerCollectorHooks) scanned(*interestPass) {}
