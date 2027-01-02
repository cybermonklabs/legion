//go:build !testhooks

package mergewindow

type windowHooks struct{}

func (windowHooks) runBeforePublishBaseSettled(*bool) {}

func (*windowHooks) countFactRead() {}
