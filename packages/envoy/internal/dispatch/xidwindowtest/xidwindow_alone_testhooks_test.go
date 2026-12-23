//go:build testhooks

package xidwindowtest

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A Measure needs its test to run alone in the process (requireMeasuredAlone). One in a parallel
// test, or in a serial subtest of one, stops before its operation runs and says why; the same
// Measure in a test that no parallel test is above runs its operation. Every measuring test of the
// api package was once made parallel, and a window then read a 9.857 ms sleep it could not place
// while other tests ran beside it (envoy-go job 137701916089). This test runs in both builds: the
// rule holds wherever Measure runs. A Record judges no window and claims nothing of the process,
// so it needs no such rule and runs in a parallel test
// (TestARecordInAParallelTestHoldsTheMarkedTransactionsStatements).
func TestAMeasureInAParallelTestStopsBeforeItMeasures(t *testing.T) {
	database := storetest.Open(t)
	tracer := NewXidTracer()
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, tracer, nil)}
	measure := func(t testing.TB) (stopped string, ran bool) {
		stopping := &stoppingTB{TB: t}
		measured := make(chan struct{})
		go func() {
			defer close(measured)
			tracer.Measure(stopping, traced.Pool, func() { ran = true })
		}()
		<-measured
		return stopping.stop(), ran
	}
	for _, test := range []struct {
		name  string
		under func(t *testing.T, body func(t *testing.T))
	}{
		{"a parallel test", func(t *testing.T, body func(t *testing.T)) {
			t.Run("parallel", func(t *testing.T) {
				t.Parallel()
				body(t)
			})
		}},
		{"a serial subtest of a parallel test", func(t *testing.T, body func(t *testing.T)) {
			t.Run("parallel", func(t *testing.T) {
				t.Parallel()
				t.Run("serial", body)
			})
		}},
	} {
		// Each row is judged inside the subtest that measures, so a run that filters a row out
		// judges nothing of it.
		t.Run(test.name, func(t *testing.T) {
			test.under(t, func(t *testing.T) {
				stopped, ran := measure(t)
				if ran {
					t.Errorf("a Measure in %s ran its operation, want it stopped before it measures", test.name)
				}
				if !strings.Contains(stopped, "t.Parallel") {
					t.Errorf("a Measure in %s stopped with %q, want a stop that names t.Parallel", test.name, stopped)
				}
			})
		})
	}
	if stopped, ran := measure(t); stopped != "" || !ran {
		t.Errorf("a Measure in a test no parallel test is above stopped with %q and ran its operation: %v, want it run", stopped, ran)
	}
}
