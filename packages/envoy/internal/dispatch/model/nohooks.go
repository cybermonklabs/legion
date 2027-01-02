//go:build !testhooks

package model

// FenceHooks is empty without the tag testhooks.
type FenceHooks struct{}

// RunAfterAnswered does nothing without the tag testhooks.
func (FenceHooks) RunAfterAnswered() {}

// RunAfterHandedOn does nothing without the tag testhooks.
func (FenceHooks) RunAfterHandedOn() {}
