//go:build !linux

package xidwindowtest

func readXidSoftirqs() xidSoftirqReading { return xidSoftirqReading{} }

func xidReadInterruptTimeCharged() bool { return false }
