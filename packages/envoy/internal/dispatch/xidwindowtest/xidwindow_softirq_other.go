//go:build !linux && testhooks

package xidwindowtest

import _ "github.com/sjawhar/envoy/internal/dispatch/asks"

func readXidSoftirqs() xidSoftirqReading { return xidSoftirqReading{} }

func xidReadInterruptTimeCharged() bool { return false }
