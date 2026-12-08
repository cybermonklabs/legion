package testwait

import (
	"bytes"
	"errors"
	"flag"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	shared "github.com/sjawhar/envoy/testwait"
)

// A deadline bound that a test takes inside a testing/synctest bubble ends on the bubble's clock,
// which starts at midnight UTC 2000-01-01, not on the wall clock: a spent give-up of a test outside
// the bubble names no wait of it while the bubble's clock has not reached its end. The "bubble"
// test takes Context's bound in a bubble and then blocks on a channel made outside it, where the
// bubble's clock cannot move; the parallel "observer" test then gives up a spent wait, and its
// collateral line names no wait of the bubble's test. The two tests run beside each other, so the
// row runs under -parallel 2 or more, and under a -timeout, for Context to take a bound.
func TestABubblesBoundIsNotEndedByTheWallClock(t *testing.T) {
	if parallel := flag.Lookup("test.parallel").Value.(flag.Getter).Get().(int); parallel < 2 {
		t.Fatalf("-parallel is %d: this row's bubble and observer tests run beside each other, so it runs under -parallel 2 or more", parallel)
	}
	if _, bounded := GiveUpAt(t); !bounded {
		t.Fatal("this row needs the test binary's deadline, for Context to take a bound: run it under a -timeout")
	}
	shared.ResetForTest()
	t.Cleanup(shared.ResetForTest)
	taken, release := make(chan struct{}), make(chan struct{})
	var line string
	t.Run("group", func(t *testing.T) {
		t.Run("bubble", func(t *testing.T) {
			t.Parallel()
			Bubble(t, func(t testing.TB) {
				if err := Context(t).Err(); err != nil {
					t.Errorf("the bubble's context had ended as the bubble began: %v", err)
				}
				close(taken)
				<-release
			})
		})
		t.Run("observer", func(t *testing.T) {
			t.Parallel()
			defer close(release)
			<-taken
			now := time.Now()
			line, _, _ = strings.Cut(shared.Diagnostics(t, shared.Wait{Began: now, End: now.Add(-time.Second), Spent: true, EndDescription: "the observer's end"}), "\n")
		})
	})
	t.Logf("the observer's collateral line: %s", line)
	if strings.Contains(line, t.Name()+"/group/bubble") {
		t.Errorf("the observer's collateral line names the bubble's bound as a completed wait, though the bubble's clock has not reached its end; want no wait of the bubble's test: %s", line)
	}
}

// A deadline bound that a test takes inside a testing/synctest bubble and that reaches its end on
// the bubble's clock while the test runs is a completed wait from then on: a spent give-up of a test
// outside the bubble names it, and the bubble's test, failing after that end, prints one dump of
// the goroutine stacks in its cleanup, under that bound. The child's "bubble" test waits in a
// bubble until Context's deadline passes on the bubble's clock, waits for the bubble's other
// goroutines to block (synctest.Wait), and tells the parallel "observer" test through a channel
// made outside the bubble; "observer" gives up a spent wait and logs its collateral line, and
// "bubble" then fails. The child runs under -parallel 2, so its two tests run beside each other.
func TestABubblesBoundEndsOnItsOwnClock(t *testing.T) {
	child := exec.Command(os.Args[0], "-test.run=^TestABubbleBoundEndsChild$", "-test.timeout="+childTimeout(t).String(), "-test.parallel=2", "-test.v")
	child.Env = append(os.Environ(), childEnv+"=1")
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	err := child.Run()
	t.Logf("the child's output (%v):\n%s\nits stderr:\n%s", err, &stdout, &stderr)
	requireNoRace(t, stdout.String(), stderr.String())
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("the child = %v, want exit status 1 from its bubble test, which fails", err)
	}
	if !strings.Contains(stdout.String(), "forcing fired: the bubble's deadline has passed on its clock") {
		t.Fatal("the child logged no line that its forcing fired")
	}
	lines := strings.Split(stdout.String(), "\n")
	bubble := "TestABubbleBoundEndsChild/group/bubble"
	collateral := "none"
	if at := slices.IndexFunc(lines, func(line string) bool {
		return strings.Contains(line, "testwait: TestABubbleBoundEndsChild/group/observer: this give-up is collateral: ")
	}); at >= 0 {
		collateral = strings.TrimSpace(lines[at])
	}
	named := ": " + bubble + ", waiting for a wait of its own until the end of the bound of "
	if !strings.Contains(collateral, named) || !strings.Contains(collateral, " testwait.Context gave at bubble_test.go:") {
		t.Errorf("the observer's collateral line does not name the bubble's bound, which ended on the bubble's clock, as the longest completed wait; want a line holding %q: %s", named, collateral)
	}
	var headers []string
	for _, line := range lines {
		if strings.Contains(line, "testwait: "+bubble+": the goroutine stacks ") {
			headers = append(headers, strings.TrimSpace(line))
		}
	}
	if len(headers) != 1 || !strings.Contains(headers[0], " testwait.Context gave at bubble_test.go:") {
		t.Errorf("the bubble's test printed %d dumps of the goroutine stacks, want one, under the bound Context gave in the bubble:\n%s", len(headers), strings.Join(headers, "\n"))
	}
}

// TestABubbleBoundEndsChild is the child of TestABubblesBoundEndsOnItsOwnClock. Its parallel
// "bubble" test takes Context's bound in a bubble and waits for that context to end, which the
// bubble's clock reaches once every goroutine of the bubble is blocked; it waits for the bubble's
// other goroutines to block again (synctest.Wait), tells "observer", waits for its give-up and
// fails. "observer" waits for word, gives up a spent wait and logs its collateral line. It runs only
// when the parent re-executes this binary.
func TestABubbleBoundEndsChild(t *testing.T) {
	if os.Getenv(childEnv) == "" {
		t.Skip(childEnv + " is not set: this test is the child of TestABubblesBoundEndsOnItsOwnClock")
	}
	ended, gaveUp := make(chan struct{}), make(chan struct{})
	t.Run("group", func(t *testing.T) {
		t.Run("bubble", func(t *testing.T) {
			t.Parallel()
			Bubble(t, func(t testing.TB) {
				<-Context(t).Done()
				synctest.Wait()
				t.Log("forcing fired: the bubble's deadline has passed on its clock")
				close(ended)
				<-gaveUp
				t.Error("the bubble's test fails after its bound ended on the bubble's clock")
			})
		})
		t.Run("observer", func(t *testing.T) {
			t.Parallel()
			defer close(gaveUp)
			<-ended
			now := time.Now()
			line, _, _ := strings.Cut(shared.Diagnostics(t, shared.Wait{Began: now, End: now.Add(-time.Second), Spent: true, EndDescription: "the observer's end"}), "\n")
			t.Log(line)
		})
	})
}
