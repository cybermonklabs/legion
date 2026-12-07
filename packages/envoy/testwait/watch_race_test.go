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
