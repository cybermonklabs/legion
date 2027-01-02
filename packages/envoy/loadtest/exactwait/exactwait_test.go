package exactwait

import (
	"context"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"
)

// A wait ends at its time while the process is idle, while half of its processors are busy, and while
// 32 connections wait at once.
// Mutant: Until sleeps for the whole wait (a wait of 0.35 ms takes more than a millisecond).
//
//nolint:paralleltest // it measures waits of less than a millisecond, which another test's work would lengthen
func TestAWaitEndsAtItsTime(t *testing.T) {
	const late = 250 * time.Microsecond
	for _, tc := range []struct {
		name          string
		busy, waiters int
	}{
		{"idle", 0, 1},
		{"half of the processors busy", runtime.GOMAXPROCS(0) / 2, 1},
		{"32 waiters", 0, 32},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			var working sync.WaitGroup
			defer working.Wait()
			defer cancel()
			for range tc.busy {
				working.Go(func() {
					for ctx.Err() == nil {
						runtime.Gosched()
					}
				})
			}
			clock := NewClock(ctx)
			for _, asked := range []time.Duration{350 * time.Microsecond, 700 * time.Microsecond, 5 * time.Millisecond} {
				var mu sync.Mutex
				var took []time.Duration
				var waiting sync.WaitGroup
				for range tc.waiters {
					waiting.Go(func() {
						for range 40 {
							began := time.Now()
							clock.Until(began.Add(asked))
							mu.Lock()
							took = append(took, time.Since(began))
							mu.Unlock()
						}
					})
				}
				waiting.Wait()
				slices.Sort(took)
				if took[0] < asked {
					t.Errorf("a wait of %v ended after %v", asked, took[0])
				}
				if middle := took[len(took)/2]; middle > asked+late {
					t.Errorf("a wait of %v took %v at the middle, want at most %v more", asked, middle, late)
				}
			}
		})
	}
}

func TestAWaitEndsWithItsContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	clock := NewClock(ctx)
	ended := make(chan struct{})
	go func() { clock.Until(time.Now().Add(time.Hour)); close(ended) }()
	cancel()
	<-ended
}
