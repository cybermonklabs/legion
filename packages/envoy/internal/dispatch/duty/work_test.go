package duty

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
)

func waitIn(w *Work) (returned <-chan struct{}) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Wait()
	}()
	return done
}

func closeIn(w *Work) (returned <-chan struct{}) {
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.Close()
	}()
	return done
}

func requireBlocked(t *testing.T, call string, returned <-chan struct{}) {
	t.Helper()
	synctest.Wait()
	select {
	case <-returned:
		t.Fatalf("%s returned while work was still running", call)
	default:
	}
}

func requireReturned(t *testing.T, call string, returned <-chan struct{}) {
	t.Helper()
	synctest.Wait()
	select {
	case <-returned:
	default:
		t.Fatalf("%s had not returned once no work was running", call)
	}
}

func ended() context.Context {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	return ctx
}

func requireRunning(t *testing.T, w *Work, want bool) {
	t.Helper()
	err := w.WaitContext(ended())
	if running := err != nil; running != want {
		t.Fatalf("work running = %t (WaitContext on an ended context answered %v), want %t", running, err, want)
	}
}

func TestWorkBegunWhileAWaitWaitsIsWaitedFor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		if !w.Begin(1) {
			t.Fatal("Begin refused the first unit")
		}
		returned := waitIn(&w)
		requireBlocked(t, "Wait", returned)
		if !w.Begin(1) {
			t.Fatal("Begin refused a unit while Wait waited")
		}
		w.Done()
		requireBlocked(t, "Wait", returned)
		w.Done()
		requireReturned(t, "Wait", returned)
	})
}

func TestWorkBegunFromZeroBeforeTheWaiterRechecksIsWaitedFor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		w.Begin(1)
		returned := waitIn(&w)
		requireBlocked(t, "Wait", returned)
		w.mu.Lock()
		w.doneLocked()
		if !w.beginLocked(1) {
			w.mu.Unlock()
			t.Fatal("beginLocked refused a unit from zero")
		}
		w.mu.Unlock()
		requireBlocked(t, "Wait", returned)
		w.Done()
		requireReturned(t, "Wait", returned)
	})
}

func TestAWaiterThatSawZeroReturnsAndLaterWorkStillCounts(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		w.Begin(1)
		first := waitIn(&w)
		requireBlocked(t, "the first Wait", first)
		w.Done()
		requireReturned(t, "the first Wait", first)
		if !w.Begin(1) {
			t.Fatal("Begin refused a unit after a Wait returned")
		}
		requireRunning(t, &w, true)
		second := waitIn(&w)
		requireBlocked(t, "the second Wait", second)
		w.Done()
		requireReturned(t, "the second Wait", second)
	})
}

func TestAWaitThatReturnedLeavesWorkFreeToBegin(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		w.Wait()
		w.Begin(1)
		w.Done()
		w.Wait()
		if w.Stopped() {
			t.Fatal("a Wait that returned stopped the work")
		}
		if !w.Begin(1) {
			t.Fatal("Begin refused a unit after a Wait returned")
		}
		returned := waitIn(&w)
		requireBlocked(t, "Wait", returned)
		w.Done()
		requireReturned(t, "Wait", returned)
	})
}

func TestStopRefusesLaterWorkAndLetsRunningWorkEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		w.Begin(1)
		w.Stop()
		if w.Begin(1) {
			t.Fatal("Begin counted a unit after Stop")
		}
		requireRunning(t, &w, true)
		returned := waitIn(&w)
		requireBlocked(t, "Wait", returned)
		w.Done()
		requireReturned(t, "Wait", returned)
		requireRunning(t, &w, false)
	})
}

func TestHeldWorkStartsAfterStopAndIsJoined(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		w.Begin(1)
		w.Stop()
		release := make(chan struct{})
		w.GoHeld(func() { <-release })
		w.Done()
		returned := waitIn(&w)
		requireBlocked(t, "Wait", returned)
		close(release)
		requireReturned(t, "Wait", returned)
		defer func() {
			if recover() == nil {
				t.Fatal("GoHeld started work beside none")
			}
		}()
		w.GoHeld(func() {})
	})
}

func TestWorkBegunWhileCloseWaitsIsRefused(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		w.Begin(1)
		returned := closeIn(&w)
		requireBlocked(t, "Close", returned)
		if w.Begin(1) {
			t.Fatal("Begin counted a unit while Close waited")
		}
		w.Done()
		requireReturned(t, "Close", returned)
	})
}

func TestBeginCountsAllOrNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		if !w.Begin(3) {
			t.Fatal("Begin(3) refused three units before Stop")
		}
		for range 2 {
			w.Done()
			requireRunning(t, &w, true)
		}
		w.Done()
		requireRunning(t, &w, false)

		w.Stop()
		if w.Begin(3) {
			t.Fatal("Begin(3) counted three units after Stop")
		}
		requireRunning(t, &w, false)
	})
}

func TestWaitContextEndsWithItsContextAndLeavesNoWaiter(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		if err := w.WaitContext(ended()); err != nil {
			t.Fatalf("WaitContext with no work running on an ended context = %v, want nil", err)
		}
		w.Begin(1)
		ctx, cancel := context.WithCancel(context.Background())
		answered := make(chan error, 1)
		go func() { answered <- w.WaitContext(ctx) }()
		synctest.Wait()
		select {
		case err := <-answered:
			t.Fatalf("WaitContext answered %v while work ran and its context had not ended", err)
		default:
		}
		cancel()
		synctest.Wait()
		select {
		case err := <-answered:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("WaitContext answered %v once its context ended, want %v", err, context.Canceled)
			}
		default:
			t.Fatal("WaitContext had not returned once its context ended")
		}
	})
}

func TestGoRunsCountedWorkAndRefusesAfterStop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		started, release := make(chan struct{}), make(chan struct{})
		if !w.Go(func() { close(started); <-release }) {
			t.Fatal("Go refused work before Stop")
		}
		synctest.Wait()
		select {
		case <-started:
		default:
			t.Fatal("Go had not run its work")
		}
		requireRunning(t, &w, true)
		returned := waitIn(&w)
		requireBlocked(t, "Wait", returned)
		close(release)
		requireReturned(t, "Wait", returned)

		w.Stop()
		ran := false
		if w.Go(func() { ran = true }) {
			t.Fatal("Go took work after Stop")
		}
		synctest.Wait()
		if ran {
			t.Fatal("Go ran work it refused")
		}
		requireRunning(t, &w, false)
	})
}

func TestStoppedReportsAStopAndCountsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		if w.Stopped() {
			t.Fatal("Stopped = true before Stop")
		}
		w.Wait()
		w.Stop()
		if !w.Stopped() {
			t.Fatal("Stopped = false after Stop")
		}
		w.Wait()
		requireRunning(t, &w, false)
	})
}

func TestRunningCountsWorkUntilItIsDone(t *testing.T) {
	t.Parallel()
	var w Work
	if got := w.Running(); got != 0 {
		t.Fatalf("Running = %d before any work began, want 0", got)
	}
	w.Begin(2)
	w.Stop()
	if got := w.Running(); got != 2 {
		t.Fatalf("Running = %d with two units begun and then stopped, want 2", got)
	}
	w.Done()
	if got := w.Running(); got != 1 {
		t.Fatalf("Running = %d after one of two units was done, want 1", got)
	}
	w.Done()
	if got := w.Running(); got != 0 {
		t.Fatalf("Running = %d after both units were done, want 0", got)
	}
}

func TestIdleClosesOnceNothingRunsAlsoAfterAStop(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		requireReturned(t, "Idle before any work began", w.Idle())
		w.Begin(2)
		first := w.Idle()
		w.Done()
		requireBlocked(t, "Idle with one of two units done", first)
		w.Done()
		requireReturned(t, "Idle with both units done", first)
		w.Begin(1)
		second := w.Idle()
		w.Stop()
		requireBlocked(t, "Idle of work begun before the stop", second)
		w.Done()
		requireReturned(t, "Idle once that work was done", second)
	})
}

func TestGoReservesEveryWorkerBeforeAnyWorkerRuns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		counts := make(chan int, 3)
		release := make(chan struct{})
		worker := func() {
			w.mu.Lock()
			counts <- w.running
			w.mu.Unlock()
			<-release
		}
		if !w.Go(worker, worker, worker) {
			t.Fatal("Go refused a batch before Stop")
		}
		synctest.Wait()
		for range 3 {
			if count := <-counts; count != 3 {
				t.Fatalf("a worker observed %d reserved workers, want all 3", count)
			}
		}
		waited := waitIn(&w)
		requireBlocked(t, "Wait", waited)
		w.Stop()
		refused := make(chan struct{}, 3)
		if w.Go(func() { refused <- struct{}{} }, func() { refused <- struct{}{} }, func() { refused <- struct{}{} }) {
			t.Fatal("Go admitted a batch after Stop")
		}
		synctest.Wait()
		if len(refused) != 0 {
			t.Fatal("a refused batch ran a worker")
		}
		close(release)
		requireReturned(t, "Wait", waited)
		requireRunning(t, &w, false)
	})
}

func TestGoBatchRacingStopAdmitsAllOrNone(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		for range 100 {
			var w Work
			release := make(chan struct{})
			started := make(chan struct{}, 3)
			worker := func() { started <- struct{}{}; <-release }
			admitted := make(chan bool, 1)
			go func() { admitted <- w.Go(worker, worker, worker) }()
			w.Stop()
			accepted := <-admitted
			synctest.Wait()
			want := 0
			if accepted {
				want = 3
			}
			if got := len(started); got != want {
				t.Fatalf("Go accepted=%t started %d workers, want %d", accepted, got, want)
			}
			close(release)
			w.Wait()
		}
	})
}

func TestAReservationHeldBeforeStopStartsItsWorkAndIsWaitedFor(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		reserved, ok := w.Reserve()
		if !ok {
			t.Fatal("Reserve refused a place before Stop")
		}
		requireRunning(t, &w, true)
		w.Stop()
		returned := waitIn(&w)
		requireBlocked(t, "Wait", returned)
		started, release := make(chan struct{}), make(chan struct{})
		reserved.Go(func() { close(started); <-release })
		synctest.Wait()
		select {
		case <-started:
		default:
			t.Fatal("the reservation held before Stop did not start its work once Stop had run")
		}
		reserved.Release()
		requireBlocked(t, "Wait", returned)
		close(release)
		requireReturned(t, "Wait", returned)
	})
}

func TestAReservationAfterStopIsRefusedAndHoldsNothing(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		w.Stop()
		if reserved, ok := w.Reserve(); ok || reserved != nil {
			t.Fatalf("Reserve after Stop answered %v, %t, want nothing held", reserved, ok)
		}
		requireRunning(t, &w, false)
	})
}

func TestAReleasedReservationGivesItsPlaceBack(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var w Work
		reserved, ok := w.Reserve()
		if !ok {
			t.Fatal("Reserve refused a place before Stop")
		}
		returned := waitIn(&w)
		requireBlocked(t, "Wait", returned)
		reserved.Release()
		reserved.Release()
		requireReturned(t, "Wait", returned)
		requireRunning(t, &w, false)
	})
}

func TestAReservationStartsOnlyOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		first func(*Reservation)
	}{
		{"after its Go", func(reserved *Reservation) { reserved.Go(func() {}) }},
		{"after its Release", func(reserved *Reservation) { reserved.Release() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var w Work
			reserved, _ := w.Reserve()
			row.first(reserved)
			defer func() {
				if recover() == nil {
					t.Fatal("a second start of one reservation did not panic")
				}
			}()
			reserved.Go(func() {})
		})
	}
}
