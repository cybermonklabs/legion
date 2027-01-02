//go:build testhooks

package mergewindowtest

import "github.com/sjawhar/envoy/internal/dispatch/delivery"

var _ testWindow = (*delivery.WindowReconcile)(nil)
