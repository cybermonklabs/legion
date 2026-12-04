//go:build unix

package testnats

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The fixtures in testdata/ are dumps of every goroutine of a test process (runtime.Stack) that ran
// a nats-server v2.15.1 whose stream delete's cleanup goroutine was made to sleep 1.5 s first, so a
// dump could hold it, captured on 2026-12-04: one right after a stream's delete, which holds the
// one goroutine that delete started, and the same process's dump 3 s later, which holds none. The
// third row is the later dump with every line naming nats-server taken out, as the dump of a
// process whose server's function names changed would read. AwaitStreamDeleteCleanups reads the
// dump again while it holds such a goroutine, ends at one that holds none, and fails the test,
// naming nats-server's frame, at one that holds no goroutine of nats-server at all. Each row hands
// the wait its dump first and the later dump at every read after it.
func TestTheCapturedGoroutineDumpsShowAStreamDeletesCleanup(t *testing.T) {
	t.Parallel()
	present := readDump(t, "stack-cleanup-present.txt")
	absent := readDump(t, "stack-cleanup-absent.txt")
	var serverless []byte
	for line := range bytes.Lines(absent) {
		if !bytes.Contains(line, []byte("nats-server")) {
			serverless = append(serverless, line...)
		}
	}
	for _, row := range []struct {
		name           string
		dump           []byte
		running        int
		hasServerFrame bool
		reads          int
		fails          bool
	}{
		{name: "a delete's goroutine running: the wait goes on", dump: present, running: 1, hasServerFrame: true, reads: 2},
		{name: "no delete's goroutine running: the wait ends", dump: absent, running: 0, hasServerFrame: true, reads: 1},
		{name: "no goroutine of nats-server: the wait fails", dump: serverless, running: 0, hasServerFrame: false, reads: 1, fails: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			running, hasServerFrame := streamDeleteCleanups(row.dump)
			if running != row.running || hasServerFrame != row.hasServerFrame {
				t.Fatalf("the dump holds %d goroutines of a stream delete and a frame of nats-server %t, want %d and %t", running, hasServerFrame, row.running, row.hasServerFrame)
			}
			reads := 0
			recorder := &fatalRecorder{TB: t}
			done := make(chan struct{})
			go func() {
				defer close(done)
				awaitStreamDeleteCleanups(recorder, func() []byte {
					reads++
					if reads == 1 {
						return row.dump
					}
					return absent
				})
			}()
			receive(t, boundOf(t), "the wait over the captured dumps to end", done)
			if reads != row.reads {
				t.Errorf("the wait read %d dumps, want %d", reads, row.reads)
			}
			switch {
			case row.fails && !strings.Contains(recorder.message, serverFrame):
				t.Errorf("the wait's failure is %q, want it to name nats-server's frame %q", recorder.message, serverFrame)
			case !row.fails && recorder.message != "":
				t.Errorf("the wait failed: %s", recorder.message)
			}
		})
	}
}

// readDump is the captured goroutine dump testdata/name.
func readDump(t *testing.T, name string) []byte {
	t.Helper()
	dump, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatalf("read the captured goroutine dump: %v", err)
	}
	return dump
}
