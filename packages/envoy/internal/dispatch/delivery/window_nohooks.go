//go:build !testhooks

package delivery

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"

type windowHooks struct{}

func (*windowHooks) passLoopHooks() duty.WokenHooks { return duty.WokenHooks{} }

func (*windowHooks) readinessLoopHooks() duty.WokenHooks { return duty.WokenHooks{} }

func (*windowHooks) runBeforeFileChoice() {}
