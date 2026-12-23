//go:build unix

package testnats

import (
	"bytes"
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

func TestSharedServerCleanupCanFinishAfterOrdinaryWaitsGiveUp(t *testing.T) {
	server, _ := Start(t)
	srv := server.natsServer()
	var report bytes.Buffer
	span := min(testwait.Margin()/2, time.Second)
	if span <= 0 {
		t.Fatal("the test binary has no cleanup margin")
	}
	held := &sharedTB{TB: deadlineTB{TB: t, end: time.Now().Add(span)}, report: &report}
	released := make(chan struct{})
	srv.SetLogger(&shutdownLogger{released: released}, false, false)
	// The shutdown stays unfinished past the ordinary give-up so using that bound reports it.
	release := time.AfterFunc(span/2, func() { close(released) })
	defer release.Stop()
	held.Cleanup(func() { server.cleanup(held) })
	held.runAfterTests()
	<-released
	srv.WaitForShutdown()
	if held.failed {
		t.Fatalf("post-test cleanup stopped at the ordinary wait deadline:\n%s", &report)
	}
}

func TestSharedServerCleanupStillStopsAtTheRealDeadline(t *testing.T) {
	server, _ := Start(t)
	srv := server.natsServer()
	var report bytes.Buffer
	held := &sharedTB{TB: deadlineTB{TB: t, end: time.Now().Add(min(testwait.Margin()/2, time.Millisecond))}, report: &report}
	released := make(chan struct{})
	srv.SetLogger(&shutdownLogger{released: released}, false, false)
	held.Cleanup(func() { server.cleanup(held) })
	held.runAfterTests()
	close(released)
	srv.WaitForShutdown()
	if !held.failed || !strings.Contains(report.String(), "had not shut down") {
		t.Fatalf("a shutdown held past its real deadline was not reported:\n%s", &report)
	}
}
