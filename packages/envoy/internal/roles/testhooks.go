//go:build testhooks

package roles

import "sync/atomic"

var openBucketHook atomic.Pointer[func()]

func beforeOpenBucket() {
	if hook := openBucketHook.Load(); hook != nil {
		(*hook)()
	}
}
