package testwait

import (
	"bytes"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

// A wait that gives up shows a reader where the test was waiting and what it last read: after its
// failure come the goroutine stacks as it gave up, the waiting goroutine's first, naming the
// function the wait was called from, and then the goroutine the test started that holds the fact
// back; and its last read prints the time an exported pointer field holds, and <nil>, not their
// addresses. A wait that holds prints no stacks, and a later wait begun past the margin says it
// prints none.
// The child's waits read a clock it moves (stepClock), so the margin passes at a step of the child.
// This row's file uses only the package's API that has no stack dump, so the same row, run through
// an overlay at a commit without the dump, fails by name. It logs the child's whole output, which
// is what a reader of a give-up sees.
func TestAGiveUpPrintsTheStacksAndWhatItsReadingHolds(t *testing.T) {
	child := exec.Command(os.Args[0], "-test.run=^TestAGiveUpDumpChild$", "-test.timeout="+childTimeout(t).String(), "-test.v")
	child.Env = append(os.Environ(), childEnv+"=1")
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	err := child.Run()
	t.Logf("the child's output (%v):\n%s\nits stderr:\n%s", err, &stdout, &stderr)
	if err == nil {
		t.Fatal("the child was meant to fail; it passed")
	}
	if strings.Contains(stdout.String()+stderr.String(), "panic: test timed out") {
		t.Fatal("the child's wait ran into the binary's deadline rather than giving up before it")
	}
	requireNoRace(t, stdout.String(), stderr.String())
	output := strings.Split(stdout.String(), "\n")
	name := "TestAGiveUpDumpChild/"
	// The count comes first: at a commit without the stacks it is this row's first failure, the one
	// its forced run records.
	if n := strings.Count(stdout.String(), "the goroutine stacks as the wait gave up: "); n != 1 {
		t.Errorf("the child printed the goroutine stacks %d times, want once: for the wait that gave up, and not for the wait that held or the one begun past the margin", n)
	}
	gaveUp := "testwait: " + name + "until: gave up waiting for the fact that never comes 30s before the test binary's deadline; last read: " +
		"{Heard:2026-11-25 10:18:06 +0000 UTC Missing:<nil>}"
	if !slices.Contains(strings.Split(stderr.String(), "\n"), gaveUp) || !strings.Contains(stdout.String(), gaveUp+"\n") {
		t.Errorf("the child wrote no give-up line, on stderr and as its failure, whose last read holds the time and the nil:\n%s", gaveUp)
	}
	if !strings.Contains(stdout.String(), "forcing fired: the clock is at the margin, and the fact has not come") {
		t.Error("the child logged no line that its forcing fired")
	}
	if !strings.Contains(stdout.String(), "--- PASS: "+name+"holds (") {
		t.Error("the child's wait that holds did not pass")
	}
	header := "testwait: " + name + "until: the goroutine stacks as the wait gave up: "
	start := slices.IndexFunc(output, func(line string) bool { return strings.Contains(line, header) })
	end := slices.IndexFunc(output, func(line string) bool {
		return strings.Contains(line, "testwait: "+name+"until: end of the goroutine stacks: ")
	})
	failed := slices.IndexFunc(output, func(line string) bool { return strings.HasPrefix(strings.TrimSpace(line), "--- FAIL: "+name+"until (") })
	failure := slices.IndexFunc(output, func(line string) bool { return strings.HasSuffix(line, gaveUp) })
	if start < 0 || end < start || failure > start || failed < end {
		t.Fatalf("the child's output holds no goroutine stacks after the wait's failure (line %d) and before its --- FAIL line (line %d): their first line at %d, their last at %d", failure, failed, start, end)
	}
	stacks := output[start:end]
	waiting, _, _ := strings.Cut(strings.Join(stacks[1:], "\n"), "\n    \n")
	for _, frame := range []struct{ in, function, why string }{
		{waiting, ".awaitTheFactThatNeverComes(", "the waiting goroutine's stack, first, names the function the wait was called from"},
		{strings.Join(stacks, "\n"), ".holdsTheFactBack(", "the stacks name the goroutine the test started that holds the fact back"},
	} {
		if !strings.Contains(frame.in, frame.function) {
			t.Errorf("%s: no frame %s in:\n%s", frame.why, frame.function, frame.in)
		}
	}
	collateral := "testwait: " + name + "receive: this give-up is collateral: "
	if !strings.Contains(stdout.String(), collateral) ||
		!strings.Contains(stdout.String(), "longest completed testwait give-up recorded so far waited") ||
		!strings.Contains(stdout.String(), name+"until, waiting for the fact that never comes") {
		t.Error("the child's wait begun past its end did not say it is collateral and name the longest completed give-up")
	}
}

// heardReading is the snapshot the child's wait hands describe: a pointer to a time it heard, which
// the wait's callback owns, and a nil pointer for one it never heard, each in an exported field,
// whose pointer describe follows. describe prints the time the one holds and <nil> for the other,
// not an address.
type heardReading struct {
	Heard, Missing *time.Time
}

// TestAGiveUpDumpChild is the child of TestAGiveUpPrintsTheStacksAndWhatItsReadingHolds. Its first
// wait holds; its second starts a goroutine that holds the fact back, takes that goroutine's word
// that it runs inside holdsTheFactBack (so the goroutine's stack names it however late the machine
// runs it), and waits, from awaitTheFactThatNeverComes, until its clock reaches the margin; its
// third begins past the margin. It runs only when the parent re-executes this binary.
func TestAGiveUpDumpChild(t *testing.T) {
	if os.Getenv(childEnv) == "" {
		t.Skip(childEnv + " is not set: this test is the child of TestAGiveUpPrintsTheStacksAndWhatItsReadingHolds")
	}
	end := childGiveUpAt(t)
	t.Run("holds", func(t *testing.T) {
		Until(t, "a reading that holds", func() (int, bool) { return 1, true })
	})
	t.Run("until", func(t *testing.T) {
		started, release := make(chan struct{}), make(chan struct{})
		t.Cleanup(func() { close(release) })
		go holdsTheFactBack(started, release)
		<-started
		awaitTheFactThatNeverComes(t, useStepClock(t, end.Add(-time.Hour)), end)
	})
	t.Run("receive", func(t *testing.T) {
		useStepClock(t, end)
		Receive(t, "a send after the margin", make(chan int))
	})
}

// awaitTheFactThatNeverComes waits until its reading holds, which it never does: its second
// reading moves the clock to the margin, end, and logs that the forcing fired.
func awaitTheFactThatNeverComes(t *testing.T, stepped *stepClock, end time.Time) {
	t.Helper()
	reads := 0
	Until(t, "the fact that never comes", func() (heardReading, bool) {
		if reads++; reads == 2 {
			stepped.set(end)
			t.Log("forcing fired: the clock is at the margin, and the fact has not come")
		}
		heard := time.Date(2026, 11, 25, 10, 18, 6, 0, time.UTC)
		return heardReading{Heard: &heard}, false
	})
}

// holdsTheFactBack is the goroutine the child's test starts, which holds the fact back until the
// test ends. It closes started once it runs, inside this function.
func holdsTheFactBack(started chan<- struct{}, release <-chan struct{}) {
	close(started)
	<-release
}

// A wait that gives up reads the spans its collateral line names on the clock it reads its end on.
// The child's waits read a clock it moves (stepClock): its first wait gives up at the margin, an
// hour after it began there; the child then moves the clock 5 s past the margin, and its second
// wait, begun there, moves it 2 s more at its one reading and gives up. So that wait's line says it
// began 5 s after its end and waited 2 s, and names the first as having waited its hour. A wait
// that read its start or its give-up on the wall clock, which in the child stands minutes before the
// margin, named a negative span there ("it began -8m59.988s after the test binary's deadline less
// 30s") and the wall clock's few milliseconds for each wait.
func TestACollateralGiveUpReadsItsSpansOnItsWaitsClock(t *testing.T) {
	child := exec.Command(os.Args[0], "-test.run=^TestACollateralGiveUpChild$", "-test.timeout="+childTimeout(t).String(), "-test.v")
	child.Env = append(os.Environ(), childEnv+"=1")
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	if err := child.Run(); err == nil {
		t.Fatalf("the child was meant to fail; it passed:\n%s\nits stderr:\n%s", &stdout, &stderr)
	}
	if strings.Contains(stdout.String()+stderr.String(), "panic: test timed out") {
		t.Fatalf("the child's wait ran into the binary's deadline rather than giving up before it:\n%s\nits stderr:\n%s", &stdout, &stderr)
	}
	requireNoRace(t, stdout.String(), stderr.String())
	if !strings.Contains(stdout.String(), "forcing fired: the clock is 5s past the margin as the second wait begins") {
		t.Errorf("the child logged no line that its forcing fired; its output:\n%s", &stdout)
	}
	output := strings.Split(stdout.String(), "\n")
	at := slices.IndexFunc(output, func(line string) bool { return strings.Contains(line, "this give-up is collateral: ") })
	if at < 0 {
		t.Fatalf("the child printed no collateral line; its output:\n%s", &stdout)
	}
	got := strings.TrimSpace(output[at])
	t.Logf("the child's collateral line: %s", got)
	name := "TestACollateralGiveUpChild/"
	want := "testwait: " + name + "collateral: this give-up is collateral: it began 5s after the test binary's deadline less 30s and waited 2s; " +
		"the longest completed testwait give-up recorded so far waited 1h0m0s: " + name + "first, waiting for a reading the margin ends"
	if got != want {
		t.Errorf("the collateral line names spans of another clock than the step clock its waits read:\n got: %s\nwant: %s", got, want)
	}
}

// TestACollateralGiveUpChild is the child of TestACollateralGiveUpReadsItsSpansOnItsWaitsClock.
// Its waits read a stepClock an hour before the margin. Its first wait's one reading moves the
// clock to the margin, where that wait gives up; the child then moves the clock 5 s past the
// margin, and its second wait, begun there, moves it 2 s more at its one reading and gives up. It
// runs only when the parent re-executes this binary.
func TestACollateralGiveUpChild(t *testing.T) {
	if os.Getenv(childEnv) == "" {
		t.Skip(childEnv + " is not set: this test is the child of TestACollateralGiveUpReadsItsSpansOnItsWaitsClock")
	}
	end := childGiveUpAt(t)
	stepped := useStepClock(t, end.Add(-time.Hour))
	t.Run("first", func(t *testing.T) {
		Until(t, "a reading the margin ends", func() (int, bool) {
			stepped.set(end)
			return 0, false
		})
	})
	stepped.set(end.Add(5 * time.Second))
	t.Log("forcing fired: the clock is 5s past the margin as the second wait begins")
	t.Run("collateral", func(t *testing.T) {
		Until(t, "a reading past the margin", func() (int, bool) {
			stepped.set(end.Add(7 * time.Second))
			return 0, false
		})
	})
}
