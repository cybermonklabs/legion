//go:build unix

package testnats

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

type shutdownLogger struct {
	logCapture
	released <-chan struct{}
}

func (l *shutdownLogger) Noticef(string, ...any) { <-l.released }

// outerDeadlineSoon sets bazel/sh/deadline.sh's outer deadline a second or two from now, before
// the deadline of the test the shared server stands in for (a minute later), so the real deadline
// is the outer one, as under a Bazel target's budget. It reckons testwait's margin first, from the
// binary's own deadline, since the margin is reckoned once per binary.
func outerDeadlineSoon(t *testing.T) (outer time.Time, test deadlineTB) {
	t.Helper()
	if testwait.Margin() <= 0 {
		t.Fatal("the test binary has no cleanup margin")
	}
	outer = time.Unix(time.Now().Add(2*time.Second).Unix(), 0)
	t.Setenv("LEGION_DEADLINE_END", fmt.Sprint(outer.Unix()))
	return outer, deadlineTB{TB: t, end: outer.Add(time.Minute)}
}

func TestSharedServerCleanupCanFinishAfterOrdinaryWaitsGiveUp(t *testing.T) {
	server, _ := Start(t)
	srv := server.natsServer()
	var report bytes.Buffer
	outer, test := outerDeadlineSoon(t)
	held := &sharedTB{TB: test, report: &report}
	released := make(chan struct{})
	srv.SetLogger(&shutdownLogger{released: released}, false, false)
	// The shutdown stays unfinished past the ordinary give-up, the margin before the outer
	// deadline, so a stop bounded by that give-up reports it.
	release := time.AfterFunc(time.Until(outer)/2, func() { close(released) })
	defer release.Stop()
	held.Cleanup(func() { server.cleanup(held) })
	held.runAfterTests()
	<-released
	srv.WaitForShutdown()
	if held.failed {
		t.Fatalf("post-test cleanup stopped before the outer deadline %s:\n%s", outer, &report)
	}
}

func TestSharedServerCleanupStillStopsAtTheRealDeadline(t *testing.T) {
	server, _ := Start(t)
	srv := server.natsServer()
	var report bytes.Buffer
	outer, test := outerDeadlineSoon(t)
	held := &sharedTB{TB: test, report: &report}
	released := make(chan struct{})
	srv.SetLogger(&shutdownLogger{released: released}, false, false)
	held.Cleanup(func() { server.cleanup(held) })
	held.runAfterTests()
	stopped := time.Now()
	close(released)
	srv.WaitForShutdown()
	if !held.failed || !strings.Contains(report.String(), "had not shut down") {
		t.Fatalf("a shutdown held past the outer deadline %s was not reported:\n%s", outer, &report)
	}
	if late := stopped.Sub(outer); late > 10*time.Second {
		t.Fatalf("the stop of a held shutdown ended %s past the outer deadline %s, toward the test's own %s", late, outer, test.end)
	}
}
