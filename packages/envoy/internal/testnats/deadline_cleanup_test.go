//go:build unix

package testnats

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

type shutdownLogger struct {
	logCapture
	released <-chan struct{}
}

func (l *shutdownLogger) Noticef(string, ...any) { <-l.released }

//nolint:paralleltest // it sets environment variables of the whole process (t.Setenv in outerDeadlineSoon, deadline_test.go).
func TestSharedServerCleanupCanFinishAfterOrdinaryWaitsGiveUp(t *testing.T) {
	server, _ := Start(t)
	srv := server.natsServer()
	var report bytes.Buffer
	outer, test := outerDeadlineSoon(t)
	held := &sharedTB{TB: test, report: &report}
	released := make(chan struct{})
	srv.SetLogger(&shutdownLogger{released: released}, false, false)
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

//nolint:paralleltest // it sets environment variables of the whole process (t.Setenv in outerDeadlineSoon, deadline_test.go).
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
