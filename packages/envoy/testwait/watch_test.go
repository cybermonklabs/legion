package testwait

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"regexp"
	"testing"
	"time"
)

// readLabelChildEnv marks the child run of TestTheLineAfterAWatchsStacksSaysHowLongAgoTheyWereRead.
const readLabelChildEnv = "TESTWAIT_READ_LABEL_CHILD"

var (
	readHeader = regexp.MustCompile(`testwait: TestReadLabelChild: the goroutine stacks read at (\S+), as the test ended, (\S+) after the end of `)
	endedLine  = regexp.MustCompile(`testwait: TestReadLabelChild: the test ended failed at (\S+), (\S+) after those stacks were read`)
)

// The line after a watch's stacks says how long before it they were read: the span from the
// moment its header says they were read to the moment it says the test ended, not the span since
// the bound ended, which the header already names. The child's test fails a second after its
// bound ended, so the two spans differ by that second.
func TestTheLineAfterAWatchsStacksSaysHowLongAgoTheyWereRead(t *testing.T) {
	deadline, ok := t.Deadline()
	if !ok {
		t.Fatal("this row needs the test binary's deadline: run it under a -timeout")
	}
	child := exec.Command(os.Args[0], "-test.run=^TestReadLabelChild$", "-test.timeout="+(time.Until(deadline)-time.Second).String(), "-test.v")
	child.Env = append(os.Environ(), readLabelChildEnv+"=1")
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	err := child.Run()
	t.Logf("the child's output (%v):\n%s\nits stderr:\n%s", err, &stdout, &stderr)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("the child = %v, want exit status 1 from its failing test", err)
	}
	if bytes.Contains(stdout.Bytes(), []byte("WARNING: DATA RACE")) || bytes.Contains(stderr.Bytes(), []byte("WARNING: DATA RACE")) {
		t.Fatal("the child reported a data race")
	}
	if !bytes.Contains(stdout.Bytes(), []byte("forcing fired: the test fails a second after its bound ended")) {
		t.Fatal("the child logged no line that its forcing fired")
	}
	header, ended := readHeader.FindSubmatch(stdout.Bytes()), endedLine.FindSubmatch(stdout.Bytes())
	if header == nil || ended == nil {
		t.Fatalf("the child printed no stacks header %q or no line after them %q", readHeader, endedLine)
	}
	read, readErr := time.Parse("15:04:05.000Z", string(header[1]))
	sinceEnd, sinceEndErr := time.ParseDuration(string(header[2]))
	end, endErr := time.Parse("15:04:05.000Z", string(ended[1]))
	sinceRead, sinceReadErr := time.ParseDuration(string(ended[2]))
	if err := errors.Join(readErr, sinceEndErr, endErr, sinceReadErr); err != nil {
		t.Fatalf("the child's header %q and line %q: %v", header[0], ended[0], err)
	}
	if sinceEnd < time.Second {
		t.Fatalf("the header says the stacks were read %s after the bound ended, want a second or more, as the child fails then: %s", sinceEnd, header[0])
	}
	between := end.Sub(read)
	if between < 0 {
		between += 24 * time.Hour
	}
	// Each clock is cut to the millisecond and the span rounded to it, so they agree within one.
	if gap := sinceRead - between; gap > time.Millisecond || gap < -time.Millisecond {
		t.Errorf("the line after the stacks says they were read %s before the test ended, but its clocks say %s (read at %s, ended at %s); the header says %s after the bound ended:\n%s\n%s",
			sinceRead, between, header[1], ended[1], sinceEnd, header[0], ended[0])
	}
}

// TestReadLabelChild is the child of TestTheLineAfterAWatchsStacksSaysHowLongAgoTheyWereRead. Its
// test hands Watch a deadline bound that ends 100 ms on, and fails a second after that bound
// ended. It runs only when the parent re-executes this binary.
func TestReadLabelChild(t *testing.T) {
	if os.Getenv(readLabelChildEnv) == "" {
		t.Skip(readLabelChildEnv + " is not set: this test is the child of TestTheLineAfterAWatchsStacksSaysHowLongAgoTheyWereRead")
	}
	end := time.Now().Add(100 * time.Millisecond)
	Watch(t, Bound{Function: "Plant", End: end, EndDescription: "the planted end"})
	// A span of real time is this row's subject: the test must end a second after its bound
	// ended, so the time since the read and the time since the bound's end differ.
	<-time.After(time.Until(end.Add(time.Second)))
	t.Log("forcing fired: the test fails a second after its bound ended")
	t.Error("the test fails a second after its bound ended")
}
