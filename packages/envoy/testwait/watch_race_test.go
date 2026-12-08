package testwait

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

const (
	sharedWatchChildEnv = "TESTWAIT_SHARED_WATCH_CHILD"
	manyEndingRows      = 200
	// leftGoroutineChildEnv marks the child run of TestAGoroutineItsTestLeftHandsWatchBoundsWithNoRace.
	leftGoroutineChildEnv = "TESTWAIT_LEFT_GOROUTINE_CHILD"
	// bodyEndsChildEnv marks the child run of TestAWatchAsItsTestsBodyEndsHasNoRace.
	bodyEndsChildEnv = "TESTWAIT_BODY_ENDS_CHILD"
	// endingRows is how many rows each child of those two rows runs, one after another.
	endingRows = 100
)

// Many tests ending at once, each while a goroutine of its own still hands bounds to Watch, leave
// the shared watch with no race and fail no row but those that fail on their own. The child runs
// 200 parallel rows; half fail. Under -race, any report is the failure this row names. The child's
// output, the stacks of each row that fails, is not logged where the row passes.
func TestManyTestsEndingAtOnceLeaveTheSharedWatchNoRace(t *testing.T) {
	stdout, _ := runChild(t, "TestManyTestsEndingAtOnceSharedWatchChild", sharedWatchChildEnv)
	failed := strings.Count(stdout, "    --- FAIL: TestManyTestsEndingAtOnceSharedWatchChild/")
	passed := strings.Count(stdout, "    --- PASS: TestManyTestsEndingAtOnceSharedWatchChild/")
	if failed != manyEndingRows/2 || passed != manyEndingRows/2 {
		t.Fatalf("the child's rows: %d failed and %d passed, want %d of each", failed, passed, manyEndingRows/2)
	}
}

// TestManyTestsEndingAtOnceSharedWatchChild is the child of
// TestManyTestsEndingAtOnceLeaveTheSharedWatchNoRace.
func TestManyTestsEndingAtOnceSharedWatchChild(t *testing.T) {
	if os.Getenv(sharedWatchChildEnv) == "" {
		t.Skip(sharedWatchChildEnv + " is not set: this test is the child of TestManyTestsEndingAtOnceLeaveTheSharedWatchNoRace")
	}
	for row := range manyEndingRows {
		t.Run(fmt.Sprint(row), func(t *testing.T) {
			t.Parallel()
			stop, stopped := make(chan struct{}), make(chan struct{})
			t.Cleanup(func() { close(stop); <-stopped })
			go func() {
				defer close(stopped)
				for {
					select {
					case <-stop:
						return
					default:
					}
					Watch(t, Bound{Function: "plant", End: time.Now().Add(time.Millisecond), Span: true, EndDescription: "the plant span"})
					runtime.Gosched()
				}
			}()
			for range 20 {
				// A span of real time is this row's subject: each span the row plants must end on the
				// wall clock the watch reads, so the row ends with ended spans to read while its
				// goroutine still hands Watch more.
				<-time.After(time.Millisecond)
				Watch(t, Bound{Function: "plant", End: time.Now().Add(time.Millisecond), Span: true, EndDescription: "the plant span"})
			}
			if row%2 == 0 {
				t.Error("half the rows fail, so their shared watch ends")
			}
		})
	}
}

// A goroutine that its test left running, and that hands Watch bounds as that test ends and after
// it has ended, leaves the shared watch with no race: testing writes a test's done field with no
// lock once the test's cleanups have run, and a Watch that asked the ended test's Failed beside
// that write would race it. The child runs 100 rows one after another; each takes a span, then
// starts a goroutine that hands Watch a span after another until the child joins it, once t.Run
// has returned, and half the rows fail. Under -race, any report is the failure this row names.
func TestAGoroutineItsTestLeftHandsWatchBoundsWithNoRace(t *testing.T) {
	stdout, _ := runChild(t, "TestAGoroutineItsTestLeftChild", leftGoroutineChildEnv)
	failed := strings.Count(stdout, "    --- FAIL: TestAGoroutineItsTestLeftChild/")
	passed := strings.Count(stdout, "    --- PASS: TestAGoroutineItsTestLeftChild/")
	if failed != endingRows/2 || passed != endingRows/2 {
		t.Fatalf("the child's rows: %d failed and %d passed, want %d of each", failed, passed, endingRows/2)
	}
}

// TestAGoroutineItsTestLeftChild is the child of TestAGoroutineItsTestLeftHandsWatchBoundsWithNoRace.
// Each row takes a span and starts a goroutine that takes one too, then hands Watch a span after
// another until the child closes stop, once t.Run has returned, so the goroutine runs on through
// the row's cleanups and past its end; the row returns once the goroutine has taken its first span.
// It runs only when the parent re-executes this binary.
func TestAGoroutineItsTestLeftChild(t *testing.T) {
	if os.Getenv(leftGoroutineChildEnv) == "" {
		t.Skip(leftGoroutineChildEnv + " is not set: this test is the child of TestAGoroutineItsTestLeftHandsWatchBoundsWithNoRace")
	}
	for row := range endingRows {
		stop, stopped := make(chan struct{}), make(chan struct{})
		t.Run(fmt.Sprint(row), func(t *testing.T) {
			Watch(t, plantSpan())
			taken := make(chan struct{})
			go func() {
				defer close(stopped)
				Watch(t, plantSpan())
				close(taken)
				handsWatchSpans(t, stop)
			}()
			<-taken
			if row%2 == 0 {
				t.Error("half the rows fail, so their watch's cleanup has a failed test to diagnose")
			}
		})
		close(stop)
		<-stopped
	}
}

// A watch that a goroutine makes as its test's body returns has no race with that test's end: the
// goroutine's first Watch, which makes the test's watcher, runs beside the test's cleanups as they
// start, before or after testing cancels the test's Context and before or after those cleanups
// have run, and each later Watch runs on as the test ends and after. The child runs 100 rows one
// after another, half of which fail. Under -race, any report is the failure this row names.
func TestAWatchAsItsTestsBodyEndsHasNoRace(t *testing.T) {
	stdout, _ := runChild(t, "TestAWatchAsItsTestsBodyEndsChild", bodyEndsChildEnv)
	failed := strings.Count(stdout, "    --- FAIL: TestAWatchAsItsTestsBodyEndsChild/")
	passed := strings.Count(stdout, "    --- PASS: TestAWatchAsItsTestsBodyEndsChild/")
	if failed != endingRows/2 || passed != endingRows/2 {
		t.Fatalf("the child's rows: %d failed and %d passed, want %d of each", failed, passed, endingRows/2)
	}
}

// TestAWatchAsItsTestsBodyEndsChild is the child of TestAWatchAsItsTestsBodyEndsHasNoRace. Each row
// takes no bound in its body: it starts a goroutine and releases it as its body returns, and the
// goroutine then hands Watch a span after another, the first making the row's watcher, until the
// child closes stop, once t.Run has returned. It runs only when the parent re-executes this binary.
func TestAWatchAsItsTestsBodyEndsChild(t *testing.T) {
	if os.Getenv(bodyEndsChildEnv) == "" {
		t.Skip(bodyEndsChildEnv + " is not set: this test is the child of TestAWatchAsItsTestsBodyEndsHasNoRace")
	}
	for row := range endingRows {
		stop, stopped := make(chan struct{}), make(chan struct{})
		t.Run(fmt.Sprint(row), func(t *testing.T) {
			returning := make(chan struct{})
			go func() {
				defer close(stopped)
				<-returning
				handsWatchSpans(t, stop)
			}()
			if row%2 == 0 {
				t.Error("half the rows fail, so a watch made as the body returns has a failed test to diagnose")
			}
			close(returning)
		})
		close(stop)
		<-stopped
	}
}

// plantSpan is a span that ends an hour on, so no failure of the test that takes it is its give-up.
func plantSpan() Bound {
	return Bound{Function: "plant", End: time.Now().Add(time.Hour), Span: true, EndDescription: "the plant span"}
}

// handsWatchSpans hands Watch one span of t's, then another after each until stop is closed.
func handsWatchSpans(t testing.TB, stop <-chan struct{}) {
	for {
		Watch(t, plantSpan())
		select {
		case <-stop:
			return
		default:
			runtime.Gosched()
		}
	}
}
