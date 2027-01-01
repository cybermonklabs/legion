package duty

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
)

func TestAGroupsFirstErrorEndsItsContextAndIsWhatWaitReturns(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		group, ctx := NewGroup(t.Context(), 0)
		first, later := errors.New("the first failure"), errors.New("a failure after the group's context ended")
		fail := make(chan struct{})
		group.Go(func() error { <-fail; return first })
		group.Go(func() error { <-ctx.Done(); return later })
		synctest.Wait()
		if err := ctx.Err(); err != nil {
			t.Fatalf("the group's context ended (%v) before any of its functions failed", err)
		}
		close(fail)
		synctest.Wait()
		if cause := context.Cause(ctx); !errors.Is(cause, first) {
			t.Fatalf("the group's context ended with cause %v once a function failed, want %v", cause, first)
		}
		if err := group.Wait(); !errors.Is(err, first) {
			t.Fatalf("Wait = %v, want %q, the error of the first function that failed", err, first)
		}
	})
}

func TestAGroupsLimitBoundsHowManyOfItsFunctionsRunAtOnce(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		group, _ := NewGroup(t.Context(), 2)
		started := make(chan struct{}, 3)
		finish := make(chan struct{})
		launched := make(chan struct{})
		go func() {
			defer close(launched)
			for range 3 {
				group.Go(func() error {
					started <- struct{}{}
					<-finish
					return nil
				})
			}
		}()
		synctest.Wait()
		if got := len(started); got != 2 {
			t.Fatalf("%d functions of a group limited to 2 run at once, want 2", got)
		}
		requireBlocked(t, "the third Go of a group limited to 2", launched)
		finish <- struct{}{}
		requireReturned(t, "the third Go of a group limited to 2", launched)
		if got := len(started); got != 3 {
			t.Fatalf("%d functions started once one of two ended, want 3", got)
		}
		close(finish)
		if err := group.Wait(); err != nil {
			t.Fatalf("Wait = %v, want nil: no function failed", err)
		}
	})
}

func TestAGroupsWaitWaitsForItsFunctionsAndEndsItsContext(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		group, ctx := NewGroup(t.Context(), 0)
		finish := make(chan struct{})
		group.Go(func() error { <-finish; return nil })
		waited := make(chan error, 1)
		go func() { waited <- group.Wait() }()
		synctest.Wait()
		select {
		case err := <-waited:
			t.Fatalf("Wait returned %v while a function of the group ran", err)
		default:
		}
		if err := ctx.Err(); err != nil {
			t.Fatalf("the group's context ended (%v) while its function ran and none had failed", err)
		}
		close(finish)
		synctest.Wait()
		select {
		case err := <-waited:
			if err != nil {
				t.Fatalf("Wait = %v, want nil: no function failed", err)
			}
		default:
			t.Fatal("Wait had not returned once the group's function had")
		}
		if ctx.Err() == nil {
			t.Fatal("the group's context had not ended once Wait returned")
		}
	})
}
