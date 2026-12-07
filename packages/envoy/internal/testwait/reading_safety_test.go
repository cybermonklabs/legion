package testwait

import (
	"bytes"
	"os"
	"os/exec"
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

// TestADescribeDoesNotRaceWithTheObjectsBehindPointers re-executes this test under -race. The child
// gives up on a reading of []*liveSocket while a goroutine writes each socket's live connection. A
// race report makes the parent fail, and is the control at the old describe, which walked through
// the pointer into connection.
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
