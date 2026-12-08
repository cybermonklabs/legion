package testwait

import (
	"bytes"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"
)

// liveSocket is a reading a test can hand Until while its producer keeps mutating the socket's
// connection. describe must report the socket value the caller handed it without reading through
// the pointer into that live connection.
type liveSocket struct {
	connection *liveConnection
}

type liveConnection struct {
	sequence int
	payload  [32]byte
}

// TestADescribeDoesNotRaceWithTheObjectsBehindPointers re-executes this test binary, so its child
// is built as the parent is, with -race where the parent has it. The child gives up on a reading of
// []*liveSocket while a goroutine writes each socket's live connection. A describe that read
// through the pointer into connection would race that writer, and the race report makes the parent
// fail.
func TestADescribeDoesNotRaceWithTheObjectsBehindPointers(t *testing.T) {
	child := exec.Command(os.Args[0], "-test.run=^TestDescribeLiveSocketsChild$", "-test.timeout="+childTimeout(t).String(), "-test.v")
	child.Env = append(os.Environ(), childEnv+"=1")
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	err := child.Run()
	t.Logf("the live-socket child's output (%v):\n%s\nits stderr:\n%s", err, &stdout, &stderr)
	if err == nil {
		t.Fatal("the child was meant to give up; it passed")
	}
	output := stdout.String() + stderr.String()
	if strings.Contains(output, "WARNING: DATA RACE") {
		t.Fatalf("describe raced the socket writer:\n%s", output)
	}
	if !strings.Contains(output, "forcing fired: a live socket writer mutates the pointers the reading hands Until") {
		t.Fatalf("the child logged no line that its forcing fired:\n%s", output)
	}
	if !strings.Contains(output, "gave up waiting for live sockets to close") {
		t.Fatalf("the child did not give up by name:\n%s", output)
	}
}

// TestDescribeLiveSocketsChild is the child of TestADescribeDoesNotRaceWithTheObjectsBehindPointers.
// It runs only when its parent re-executes this binary.
func TestDescribeLiveSocketsChild(t *testing.T) {
	if os.Getenv(childEnv) == "" {
		t.Skip(childEnv + " is not set: this test is the child of TestADescribeDoesNotRaceWithTheObjectsBehindPointers")
	}
	socket := &liveSocket{connection: &liveConnection{}}
	started, stop, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		close(started)
		for {
			select {
			case <-stop:
				return
			default:
			}
			socket.connection.sequence++
			socket.connection.payload[0]++
		}
	}()
	<-started
	t.Log("forcing fired: a live socket writer mutates the pointers the reading hands Until")
	t.Cleanup(func() { close(stop); <-stopped })
	end := childGiveUpAt(t)
	stepped := useStepClock(t, end.Add(-time.Hour))
	reads := 0
	Until(t, "live sockets to close", func() ([]*liveSocket, bool) {
		if reads++; reads == 2 {
			stepped.set(end)
		}
		return []*liveSocket{socket}, false
	})
}

// bufferedLog is a reading whose unexported field points at a log a goroutine keeps writing: a
// describe that called the buffer's String method, or followed the pointer, would read that log
// while it is written.
type bufferedLog struct {
	log *bytes.Buffer
}

// TestADescribePrintsAnUnexportedFieldsPointerAsItsAddress re-executes this test binary. The child
// gives up on a bufferedLog while a goroutine keeps writing the buffer its unexported field points
// at. Describe calls no method of an unexported field's value and follows no pointer it holds, so
// the last read prints the field as its address, as %+v prints it, and a child built with -race
// reports no race with the writer. A describe that printed the buffer's text fails the row
// whether or not the race detector runs.
func TestADescribePrintsAnUnexportedFieldsPointerAsItsAddress(t *testing.T) {
	child := exec.Command(os.Args[0], "-test.run=^TestDescribeUnexportedLogChild$", "-test.timeout="+childTimeout(t).String(), "-test.v")
	child.Env = append(os.Environ(), childEnv+"=1")
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	err := child.Run()
	t.Logf("the unexported-log child's output (%v):\n%s\nits stderr:\n%s", err, &stdout, &stderr)
	if err == nil {
		t.Fatal("the child was meant to give up; it passed")
	}
	output := stdout.String() + stderr.String()
	if strings.Contains(output, "WARNING: DATA RACE") {
		t.Fatalf("describe raced the log's writer:\n%s", output)
	}
	if !strings.Contains(output, "forcing fired: a writer keeps writing the log the reading's unexported field points at") {
		t.Fatalf("the child logged no line that its forcing fired:\n%s", output)
	}
	if !strings.Contains(output, "gave up waiting for a line the log never gets") {
		t.Fatalf("the child did not give up by name:\n%s", output)
	}
	if !regexp.MustCompile(`last read: \{log:0x[0-9a-f]+\}`).MatchString(output) {
		t.Fatalf("the last read does not print the unexported field as its address, as %%+v prints it:\n%s", output)
	}
}

// TestDescribeUnexportedLogChild is the child of
// TestADescribePrintsAnUnexportedFieldsPointerAsItsAddress. It runs only when its parent
// re-executes this binary.
func TestDescribeUnexportedLogChild(t *testing.T) {
	if os.Getenv(childEnv) == "" {
		t.Skip(childEnv + " is not set: this test is the child of TestADescribePrintsAnUnexportedFieldsPointerAsItsAddress")
	}
	var log bytes.Buffer
	writing, stop, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		for wrote := false; ; wrote = true {
			select {
			case <-stop:
				return
			default:
			}
			log.WriteString("the writer's next line\n")
			if log.Len() > 4<<10 {
				log.Reset()
			}
			if !wrote {
				close(writing)
			}
		}
	}()
	<-writing
	t.Log("forcing fired: a writer keeps writing the log the reading's unexported field points at")
	t.Cleanup(func() { close(stop); <-stopped })
	end := childGiveUpAt(t)
	stepped := useStepClock(t, end.Add(-time.Hour))
	reads := 0
	Until(t, "a line the log never gets", func() (bufferedLog, bool) {
		if reads++; reads == 2 {
			stepped.set(end)
		}
		return bufferedLog{log: &log}, false
	})
}
