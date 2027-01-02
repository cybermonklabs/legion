package testcleanup

import (
	"sync"
	"testing"
	"time"
)

type probe struct {
	n     int
	total time.Duration
	first time.Time
}

var probes sync.Map

func Add(tb testing.TB, f func()) {
	value, loaded := probes.LoadOrStore(tb, &probe{})
	p := value.(*probe)
	if !loaded {
		tb.Cleanup(func() {
			if p.n > 0 {
				tb.Logf("PROBE teardown %s: %d cleanups took %.3fs, the first began %.3fs before", tb.Name(), p.n, p.total.Seconds(), time.Since(p.first).Seconds())
			}
			probes.Delete(tb)
		})
	}
	tb.Cleanup(func() {
		run := f
		f = nil
		began := time.Now()
		if p.first.IsZero() {
			p.first = began
		}
		run()
		p.n++
		p.total += time.Since(began)
	})
}
