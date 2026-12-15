package testwait

import (
	"bytes"
	"context"
	"io"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// fatalRecorder lets Fail complete its real reporting path without failing this test.
type fatalRecorder struct {
	testing.TB
	name   string
	failed bool
	output bytes.Buffer
}

func (t *fatalRecorder) Name() string          { return t.name }
func (t *fatalRecorder) Failed() bool          { return t.failed }
func (t *fatalRecorder) Fatalf(string, ...any) { t.failed = true }
func (t *fatalRecorder) Output() io.Writer     { return &t.output }

// Context keeps each recorder's watcher separate from the running test's (watcherKey).
func (t *fatalRecorder) Context() context.Context { return context.Background() }

func resetDiagnostics(t *testing.T) {
	t.Helper()
	binary.Lock()
	previous := binary.longest
	previousBound := binary.longestBound
	printed := binary.stacksPrinted
	binary.longest = nil
	binary.longestBound = nil
	binary.stacksPrinted = true
	binary.Unlock()
	t.Cleanup(func() {
		binary.Lock()
		binary.longest = previous
		binary.longestBound = previousBound
		binary.stacksPrinted = printed
		binary.Unlock()
	})
}

func TestElapsedBoundDoesNotInventCompletedWait(t *testing.T) {
	// The bubble's clock is a controlled stand-in for the binary clock in this test.
	start := processStart
	processStart = time.Date(1999, 1, 1, 0, 0, 0, 0, time.UTC)
	defer func() { processStart = start }()
	synctest.Test(t, func(t *testing.T) {
		resetDiagnostics(t)
		now := time.Now()
		owner := &fatalRecorder{TB: t, name: "successful-owner"}
		Watch(owner, Bound{Function: "Remaining", Began: now, End: now.Add(time.Second)})
		// The operation under the bound succeeds before the bound ends.
		ready := make(chan struct{}, 1)
		ready <- struct{}{}
		<-ready
		time.Sleep(time.Second)
		synctest.Wait()

		now = time.Now()
		text, _ := diagnostics(t, Wait{Began: now, End: now.Add(-time.Millisecond), GaveUp: now, EndDescription: "the deadline"}, "")
		if strings.Contains(text, "successful-owner, waiting for") {
			t.Fatalf("a successful wait was attributed as a give-up: %s", text)
		}
		if !strings.Contains(text, "no completed testwait give-up is recorded yet") {
			t.Fatalf("missing absence of a completed give-up: %s", text)
		}
		if !strings.Contains(text, "successful-owner") || !strings.Contains(text, "does not prove") {
			t.Fatalf("missing qualified elapsed bound: %s", text)
		}
	})
}

func TestUnfinishedWaitRetainsElapsedBound(t *testing.T) {
	start := processStart
	processStart = time.Date(1999, 1, 1, 0, 0, 0, 0, time.UTC)
	defer func() { processStart = start }()
	synctest.Test(t, func(t *testing.T) {
		resetDiagnostics(t)
		now := time.Now()
		owner := &fatalRecorder{TB: t, name: "unfinished-owner"}
		Watch(owner, Bound{Function: "Context", Began: now, End: now.Add(time.Second)})
		release := make(chan struct{})
		done := make(chan struct{})
		go func() {
			<-release
			close(done)
		}()
		time.Sleep(time.Second)
		synctest.Wait()
		now = time.Now()
		text, _ := diagnostics(t, Wait{Began: now, End: now.Add(-time.Millisecond), GaveUp: now, EndDescription: "the deadline"}, "")
		close(release)
		<-done
		if !strings.Contains(text, "unfinished-owner") || !strings.Contains(text, "does not prove") {
			t.Fatalf("missing qualified bound of the unfinished operation: %s", text)
		}
		if !strings.Contains(text, "no completed testwait give-up is recorded yet") {
			t.Fatalf("an unfinished operation was reported as a completed give-up: %s", text)
		}
	})
}

func TestObservedFailedWaitIsAttributed(t *testing.T) {
	resetDiagnostics(t)
	now := time.Now()
	owner := &fatalRecorder{TB: t, name: "failed-owner"}
	Fail(owner, "timed out", Wait{What: "the missing result", Began: now, End: now.Add(time.Second), GaveUp: now.Add(time.Second)})
	text, _ := diagnostics(t, Wait{Began: now, End: now.Add(-time.Millisecond), GaveUp: now, EndDescription: "the deadline"}, "")
	if !strings.Contains(text, "failed-owner, waiting for the missing result") {
		t.Fatalf("missing observed failure attribution: %s", text)
	}
}

func TestSpentBoundReportsTheActualGiveUpWithoutDuplicateStacks(t *testing.T) {
	resetDiagnostics(t)
	now := time.Now()
	gaveUp := &fatalRecorder{TB: t, name: "failed-owner"}
	Fail(gaveUp, "timed out", Wait{What: "the missing result", Began: now, End: now.Add(time.Second), GaveUp: now.Add(time.Second)})

	spent := &fatalRecorder{TB: t, name: "spent-owner"}
	Watch(spent, Bound{Function: "Remaining", Began: now, End: now.Add(-time.Second), EndDescription: DeadlineLess(30 * time.Second)})
	w := watcherOf(spent)
	w.mu.Unlock()
	if w.diagnose(spent, time.Now()) {
		t.Fatal("a bound already spent when issued reported that it read the stacks")
	}
	out := spent.output.String()
	if !strings.Contains(out, "failed-owner, waiting for the missing result") {
		t.Fatalf("a spent bound did not name the actual give-up: %s", out)
	}
	if !strings.Contains(out, "its stacks were not read") {
		t.Fatalf("a spent bound did not say why it read no stacks: %s", out)
	}
	if strings.Contains(out, "the goroutine stacks") {
		t.Fatalf("a spent bound printed a second stack dump: %s", out)
	}
}
