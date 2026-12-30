//go:build !testhooks

package poolguard

type xidWindowMark struct{}

func (*xidWindowMark) clear() {}
