//go:build natslive

package replay_test

import (
	"syscall"
	"testing"
	"time"
)

func cpuNow(who int) time.Duration {
	var ru syscall.Rusage
	_ = syscall.Getrusage(who, &ru)
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

func probe(t testing.TB, label string) func() {
	start, self, kids := time.Now(), cpuNow(syscall.RUSAGE_SELF), cpuNow(syscall.RUSAGE_CHILDREN)
	return func() {
		t.Logf("PROBE %s wall=%s selfcpu=%s childcpu=%s", label, time.Since(start).Round(time.Millisecond),
			(cpuNow(syscall.RUSAGE_SELF) - self).Round(time.Millisecond), (cpuNow(syscall.RUSAGE_CHILDREN) - kids).Round(time.Millisecond))
	}
}
