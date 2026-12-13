package testcleanup

import (
	"runtime"
	"slices"
	"testing"
	"weak"
)

// What a cleanup captured stays live while testing holds the finished test when the cleanup was
// registered with t.Cleanup, and is released when it was registered with Add. The subtest's *T is
// kept here the way testing keeps a finished parallel test in its parent's list of parallel
// subtests until they have all ended.
func TestAFinishedTestKeepsNothingItsCleanupCaptured(t *testing.T) {
	for _, test := range []struct {
		name     string
		register func(testing.TB, func())
		kept     bool
	}{
		// The control: if testing ever drops a cleanup it has run, this row fails and this
		// package is no longer needed.
		{"t.Cleanup", func(tb testing.TB, f func()) { tb.Cleanup(f) }, true},
		{"Add", Add, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			var held *testing.T
			var captured weak.Pointer[[1 << 20]byte]
			ran := false
			t.Run("finished", func(t *testing.T) {
				held = t
				block := new([1 << 20]byte)
				captured = weak.Make(block)
				test.register(t, func() { block[0] = 1; ran = true })
			})
			if !ran {
				t.Fatal("the cleanup did not run when its test ended")
			}
			runtime.GC()
			if kept := captured.Value() != nil; kept != test.kept {
				t.Fatalf("what the finished test's cleanup captured is kept = %t, want %t", kept, test.kept)
			}
			runtime.KeepAlive(held)
		})
	}
}

func TestAddAcceptsANoncomparableTestWrapper(t *testing.T) {
	t.Parallel()
	ran := false
	t.Cleanup(func() {
		if !ran {
			t.Error("the wrapper's cleanup did not run")
		}
	})
	wrapper := struct {
		testing.TB
		values []string
	}{TB: t}
	Add(wrapper, func() { ran = true })
}

func TestAScopeDrainsOnceInReverseOrder(t *testing.T) {
	t.Parallel()
	var got []string
	drain := Scope(t)
	Add(t, func() { got = append(got, "first") })
	Add(t, func() { got = append(got, "second") })
	drain()
	drain()
	if want := []string{"second", "first"}; !slices.Equal(got, want) {
		t.Fatalf("drained cleanups = %v, want %v", got, want)
	}
	Add(t, func() {
		if want := []string{"second", "first"}; !slices.Equal(got, want) {
			t.Errorf("cleanups ran again at test teardown: %v", got)
		}
	})
}

func TestNestedScopesKeepTheirParentsCleanupsPending(t *testing.T) {
	t.Parallel()
	var got []string
	outer := Scope(t)
	Add(t, func() { got = append(got, "outer first") })
	inner := Scope(t)
	Add(t, func() { got = append(got, "inner") })
	inner()
	inner()
	if want := []string{"inner"}; !slices.Equal(got, want) {
		t.Fatalf("inner scope drained %v, want %v", got, want)
	}
	Add(t, func() { got = append(got, "outer last") })
	outer()
	if want := []string{"inner", "outer last", "outer first"}; !slices.Equal(got, want) {
		t.Fatalf("nested cleanups = %v, want %v", got, want)
	}
}

func TestDrainingAParentScopeAlsoDrainsAnOpenChild(t *testing.T) {
	t.Parallel()
	var got []string
	outer := Scope(t)
	Add(t, func() { got = append(got, "outer") })
	inner := Scope(t)
	Add(t, func() { got = append(got, "inner") })
	outer()
	inner()
	if want := []string{"inner", "outer"}; !slices.Equal(got, want) {
		t.Fatalf("parent drain = %v, want %v", got, want)
	}
}

func TestAParentDrainDuringAChildCleanupDoesNotReenterTheChild(t *testing.T) {
	t.Parallel()
	var got []string
	outer := Scope(t)
	Add(t, func() { got = append(got, "outer") })
	inner := Scope(t)
	Add(t, func() {
		got = append(got, "inner starts")
		outer()
		got = append(got, "inner ends")
	})
	inner()
	outer()
	if want := []string{"inner starts", "inner ends", "outer"}; !slices.Equal(got, want) {
		t.Fatalf("reentrant parent drain = %v, want %v", got, want)
	}
}

func TestAScopeDrainsCleanupsRegisteredDuringItsDrain(t *testing.T) {
	t.Parallel()
	var got []string
	drain := Scope(t)
	Add(t, func() { got = append(got, "oldest") })
	Add(t, func() {
		got = append(got, "newest")
		Add(t, func() { got = append(got, "added") })
		Scope(t)
		Add(t, func() { got = append(got, "nested added") })
		drain()
	})
	drain()
	if want := []string{"newest", "nested added", "added", "oldest"}; !slices.Equal(got, want) {
		t.Fatalf("drain with new registrations = %v, want %v", got, want)
	}
}

func TestAScopeDrainsBeforeItsSourceClosesAfterGoexit(t *testing.T) {
	t.Parallel()
	for _, exitInCleanup := range []bool{false, true} {
		var got []string
		done := make(chan struct{})
		go func() {
			defer close(done)
			defer func() { got = append(got, "source closed") }()
			drain := Scope(t)
			defer drain()
			Add(t, func() { got = append(got, "service stopped") })
			Add(t, func() {
				got = append(got, "hold released")
				Add(t, func() { got = append(got, "added") })
				if exitInCleanup {
					runtime.Goexit()
				}
			})
			runtime.Goexit()
		}()
		<-done
		if want := []string{"hold released", "added", "service stopped", "source closed"}; !slices.Equal(got, want) {
			t.Fatalf("Goexit in cleanup=%t: teardown = %v, want %v", exitInCleanup, got, want)
		}
	}
}

func TestAnUndrainedScopeRunsAtTestTeardown(t *testing.T) {
	t.Parallel()
	var ran bool
	Add(t, func() {
		if !ran {
			t.Error("test teardown left the scope's cleanup pending")
		}
	})
	Scope(t)
	Add(t, func() { ran = true })
}
