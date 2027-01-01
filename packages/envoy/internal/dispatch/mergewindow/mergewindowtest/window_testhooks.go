//go:build testhooks

package mergewindowtest

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"

var _ testWindow = (*delivery.WindowReconcile)(nil)
