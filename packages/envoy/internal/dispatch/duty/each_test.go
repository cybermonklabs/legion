package duty

import (
	"sync/atomic"
	"testing"
	"testing/synctest"
)

func TestEachRunsItsPlacesAtOneTimeAndReturnsAfterTheLast(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const count = 3
		var started, ended atomic.Int32
		all := make(chan struct{})
		var places [count]int
		Each(count, func(place int) {
			if started.Add(1) == count {
				close(all)
			}
			<-all
			places[place]++
			ended.Add(1)
		})
		if got := ended.Load(); got != count || places != [count]int{1, 1, 1} {
			t.Errorf("Each returned after %d of %d places ended, and ran them %v times, want each once", got, count, places)
		}
	})
}

func TestEachHandsAPanicToItsCallerOnceEveryPlaceHasEnded(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var ended atomic.Int32
		panicked := make(chan struct{})
		cause := func() (cause any) {
			defer func() { cause = recover() }()
			Each(3, func(place int) {
				if place == 1 {
					defer close(panicked)
					panic("the second place failed")
				}
				<-panicked
				ended.Add(1)
			})
			return nil
		}()
		if cause != "the second place failed" || ended.Load() != 2 {
			t.Errorf("Each panicked with %v after %d of the other 2 places ended, want the second place's own panic after both", cause, ended.Load())
		}
	})
}
