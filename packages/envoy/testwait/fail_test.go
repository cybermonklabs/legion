package testwait

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// doubleChildEnv marks the child run of TestAGiveUpOfADoubleFailsThroughItsFatalf.
const doubleChildEnv = "TESTWAIT_DOUBLE_CHILD"

// A give-up fails its testing.TB through Fatalf, as main's waits fail it (D11). The child's tests
// run in order. Its "goexit" test hands a wait that gives up a double whose Fatalf keeps the text
// and ends the goroutine, run on a goroutine of its own, and its "panic" test one whose Fatalf
// panics; each double embeds its test, reads the give-up's text through its Fatalf, and fails
// nothing, so its test passes and prints no stacks. Its "spent" test then gives up a spent wait:
// the doubles recorded no wait and printed no stacks, so its collateral line names no wait of
// theirs and the stacks follow it. Its "wrapper" test hands the wait a wrapper that embeds the
// *testing.T and keeps its Fatalf, which fails with the failure line, then the stacks, the waiting
// function's first, then --- FAIL; its "later" test's spent give-up names that wait as the longest
// completed one.
func TestAGiveUpOfADoubleFailsThroughItsFatalf(t *testing.T) {
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("this row needs the test binary's deadline: run it under a -timeout")
	}
	child := exec.Command(os.Args[0], "-test.run=^TestDoubleGiveUpsChild$", "-test.timeout="+(time.Until(deadline)-time.Second).String(), "-test.v")
	child.Env = append(os.Environ(), doubleChildEnv+"=1")
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	err := child.Run()
	t.Logf("the child's output (%v):\n%s\nits stderr:\n%s", err, &stdout, &stderr)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("the child = %v, want exit status 1 from its real tests' give-ups", err)
	}
	if strings.Contains(stdout.String()+stderr.String(), "WARNING: DATA RACE") {
		t.Fatal("the child reported a data race")
	}
	out := stdout.String()
	lines := strings.Split(out, "\n")
	name := "TestDoubleGiveUpsChild/"

	for _, double := range []string{"goexit", "panic"} {
		if !strings.Contains(out, "--- PASS: "+name+double+" (") {
			t.Errorf("the %s double's test did not pass: its give-up failed the test the double embeds", double)
		}
		if read := "the " + double + " double's Fatalf read: testwait: " + name + double + ": gave up waiting for a fact the " + double + " double never sees"; !strings.Contains(out, read) {
			t.Errorf("the %s double's Fatalf did not read the give-up's text; want a line holding %q", double, read)
		}
		if strings.Contains(out, "testwait: "+name+double+": the goroutine stacks") {
			t.Errorf("the %s double's test printed goroutine stacks, though it passed", double)
		}
	}

	collateral := lineFrom(lines, 0, "testwait: "+name+"spent: this give-up is collateral: ")
	header := lineFrom(lines, collateral, "testwait: "+name+"spent: the goroutine stacks as the wait gave up: ")
	if header < 0 {
		t.Errorf("the spent test printed no collateral line followed by the goroutine stacks: at lines %d, %d", collateral, header)
	} else if !strings.Contains(lines[collateral], "no completed testwait give-up is recorded yet") || strings.Contains(lines[collateral], "double never sees") {
		t.Errorf("the spent test's collateral line names a wait, which only the doubles' give-ups could have recorded: %s", lines[collateral])
	}

	failure := lineFrom(lines, 0, "testwait: "+name+"wrapper: gave up waiting for a fact the wrapper's test never sees")
	header = lineFrom(lines, failure, "testwait: "+name+"wrapper: the goroutine stacks as the wait gave up: ")
	end := lineFrom(lines, header, "testwait: "+name+"wrapper: end of the goroutine stacks: ")
	failed := lineFrom(lines, end, "--- FAIL: "+name+"wrapper (")
	if failed < 0 {
		t.Errorf("the wrapper's test printed no failure line, stacks and --- FAIL in that order: at lines %d, %d to %d, %d", failure, header, end, failed)
	} else if waiting, _, _ := strings.Cut(strings.Join(lines[header+1:end], "\n"), "\n    \n"); !strings.Contains(waiting, ".givesUp(") {
		t.Errorf("the wrapper's first stack, the waiting goroutine's, names no givesUp:\n%s", waiting)
	}

	later := lineFrom(lines, 0, "testwait: "+name+"later: this give-up is collateral: ")
	if want := "the longest completed testwait give-up recorded so far waited 1h0m0s: " + name + "wrapper, waiting for a fact the wrapper's test never sees"; later < 0 || !strings.Contains(lines[later], want) {
		t.Errorf("the later test's spent give-up does not name the wrapper's wait as the longest completed one; want a collateral line holding %q", want)
	} else if failed := lineFrom(lines, later, "--- FAIL: "+name+"later ("); failed < 0 || slices.ContainsFunc(lines[later:failed], func(line string) bool { return strings.Contains(line, "the goroutine stacks") }) {
		t.Errorf("the later test's spent give-up printed stacks after the wrapper's, or no --- FAIL:\n%s", strings.Join(lines[later:], "\n"))
	}
}

// TestDoubleGiveUpsChild is the child of TestAGiveUpOfADoubleFailsThroughItsFatalf. It runs only
// when the parent re-executes this binary.
func TestDoubleGiveUpsChild(t *testing.T) {
	if os.Getenv(doubleChildEnv) == "" {
		t.Skip(doubleChildEnv + " is not set: this test is the child of TestAGiveUpOfADoubleFailsThroughItsFatalf")
	}
	t.Run("goexit", func(t *testing.T) {
		double := &goexitDouble{TB: t}
		done := make(chan struct{})
		// On the test's own goroutine a Goexit ends the test, which then fails as one that ended
		// early: the double runs on a goroutine of its own, as failureOf runs it.
		go func() {
			defer close(done)
			givesUp(double, "a fact the goexit double never sees")
		}()
		<-done
		t.Logf("the goexit double's Fatalf read: %s", double.text)
	})
	t.Run("panic", func(t *testing.T) {
		raised := panicked(func() { givesUp(panicDouble{TB: t}, "a fact the panic double never sees") })
		t.Logf("the panic double's Fatalf read: %v", raised)
	})
	t.Run("spent", func(t *testing.T) {
		now := time.Now()
		Fail(t, "testwait: "+t.Name()+": gave up a wait that began a second after its end",
			Wait{What: "a fact after its end", Began: now, End: now.Add(-time.Second), Spent: true, EndDescription: "the planted end"})
	})
	t.Run("wrapper", func(t *testing.T) {
		givesUp(wrapper{T: t, at: time.Now()}, "a fact the wrapper's test never sees")
	})
	t.Run("later", func(t *testing.T) {
		now := time.Now()
		Fail(t, "testwait: "+t.Name()+": gave up a wait that began a second after its end",
			Wait{What: "a fact after its end", Began: now, End: now.Add(-time.Second), Spent: true, EndDescription: "the planted end"})
	})
}

// givesUp fails t as a wait for what that waited an hour, to its end, gives up.
func givesUp(t testing.TB, what string) {
	t.Helper()
	now := time.Now()
	Fail(t, "testwait: "+t.Name()+": gave up waiting for "+what,
		Wait{What: what, Began: now.Add(-time.Hour), End: now, GaveUp: now, EndDescription: "the planted end"})
}

// goexitDouble is a testing.TB whose Fatalf keeps its text and ends the goroutine, as testing's
// does, without failing the test it embeds.
type goexitDouble struct {
	testing.TB
	text string
}

func (d *goexitDouble) Fatalf(format string, args ...any) {
	d.text = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

// panicDouble is a testing.TB whose Fatalf panics with its text, without failing the test it
// embeds.
type panicDouble struct{ testing.TB }

func (d panicDouble) Fatalf(format string, args ...any) { panic(fmt.Sprintf(format, args...)) }

// panicked runs call and returns what it panicked with, or nil.
func panicked(call func()) (raised any) {
	defer func() { raised = recover() }()
	call()
	return nil
}

// wrapper embeds a *testing.T and keeps its Fatalf, as the daemon's plantedDeadline does.
type wrapper struct {
	*testing.T
	at time.Time
}

func (w wrapper) Deadline() (time.Time, bool) { return w.at, true }
