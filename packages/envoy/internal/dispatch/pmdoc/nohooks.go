//go:build !testhooks

package pmdoc

func createsStaged() bool { return false }

func panicOnText([]byte) {}
