//go:build cgo

package mdengine

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"
)

// Five isolates of the default heap limit, each reading past it at once, fill the heap every
// isolate of the process shares and end the process, where four are each refused and the process
// goes on.
func TestNewRefusesMoreIsolatesThanTheSharedHeapHoldsAtTheirLimit(t *testing.T) {
	if engine, err := New(Config{Instances: 5}); err == nil {
		engine.Close()
		t.Fatal("New made an engine of five isolates of the default heap limit")
	}
	engine, err := New(Config{Instances: 4})
	if err != nil {
		t.Fatalf("New refused an engine of four isolates of the default heap limit: %v", err)
	}
	engine.Close()
}

// While another engine's isolates hold all but less than a heap limit of the shared heap, a call
// that needs a new isolate waits rather than makes one, its context ends the wait, and it goes on
// once that engine closes.
func TestACallWaitsForTheRoomAnotherEnginesIsolatesHold(t *testing.T) {
	f := readFixture(t)
	// A minute bounds each wait, so that an isolate another test left in the shared heap fails this
	// test rather than hangs it.
	ctx, stop := context.WithTimeout(context.Background(), time.Minute)
	defer stop()
	waiting := startEngine(t, Config{Instances: 2}, f.Schema)
	holding := startEngine(t, Config{Instances: 3}, f.Schema)
	var held []*instance
	for range 3 {
		inst, err := holding.acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		held = append(held, inst)
	}
	own, err := waiting.acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	if inst, err := waiting.acquire(short); !errors.Is(err, context.DeadlineExceeded) {
		if err == nil {
			waiting.release(inst, false)
		}
		t.Fatalf("with four isolates of the default heap limit made, a fifth answered %v, want a wait its context ends", err)
	}
	acquired := make(chan error, 1)
	go func() {
		inst, err := waiting.acquire(ctx)
		if err == nil {
			waiting.release(inst, false)
		}
		acquired <- err
	}()
	for _, inst := range held {
		holding.release(inst, false)
	}
	holding.Close()
	if err := <-acquired; err != nil {
		t.Fatalf("the waiting call took no isolate after the other engine closed: %v", err)
	}
	waiting.release(own, false)
}

// manyReadsCopy marks the copy of the test binary that
// TestADefaultEngineUnderGOMAXPROCS72AnswersSeventyTwoReadsAtOnce starts.
const manyReadsCopy = "MDENGINE_MANY_READS_COPY"

// An engine of one isolate for each CPU, given 72 reads at once, fills the heap every isolate of
// the process shares and ends the process inside V8. The reads run in a copy of the test binary,
// so a crash ends the copy and fails this test.
func TestADefaultEngineUnderGOMAXPROCS72AnswersSeventyTwoReadsAtOnce(t *testing.T) {
	if os.Getenv(manyReadsCopy) != "" {
		readAtOnce(t, 72)
		return
	}
	copied := exec.Command(os.Args[0], "-test.run=^TestADefaultEngineUnderGOMAXPROCS72AnswersSeventyTwoReadsAtOnce$", "-test.count=1", "-test.v")
	copied.Env = append(os.Environ(), manyReadsCopy+"=1", "GOMAXPROCS=72")
	out, err := copied.CombinedOutput()
	if err != nil {
		var cause []string
		for _, line := range strings.Split(string(out), "\n") {
			// A test's own message stands indented by spaces; a goroutine's frames by a tab.
			message := strings.HasPrefix(line, "    ") && strings.Contains(line, "_test.go:")
			if strings.HasPrefix(line, "# Fatal") || strings.HasPrefix(line, "SIG") || message {
				cause = append(cause, line)
			}
		}
		if cause == nil {
			cause = []string{string(out[max(0, len(out)-4000):])}
		}
		t.Fatalf("the copy under GOMAXPROCS 72 ended with %v:\n%s", err, strings.Join(cause, "\n"))
	}
}

// readAtOnce reads 150 KB of the fixture's Markdown through a default engine from reads goroutines
// at once.
func readAtOnce(t *testing.T, reads int) {
	f := readFixture(t)
	engine := startEngine(t, Config{}, f.Schema)
	var document strings.Builder
	for _, part := range strings.SplitAfter(mebibyteDocument(t, f), "\n\n") {
		if document.Len() >= 150_000 {
			break
		}
		document.WriteString(part)
	}
	markdown := document.String()
	var wait sync.WaitGroup
	failures := make(chan error, reads)
	for range reads {
		wait.Go(func() {
			if _, err := engine.Read(context.Background(), markdown, strictPolicy, true); err != nil {
				failures <- err
			}
		})
	}
	wait.Wait()
	close(failures)
	for err := range failures {
		t.Error(err)
	}
	t.Logf("%d reads at once through %d isolates", reads, len(engine.slots))
}
