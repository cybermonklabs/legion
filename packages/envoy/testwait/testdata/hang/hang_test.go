// Package hang is the planted hang of packages/envoy/testwait/alarm.test.sh: a test binary whose
// TestMain spends HANG_SETUP (a Go duration) before its tests, as a TestMain that makes a database
// template does, and whose one test then waits for ever. With HANG_WITHOUT_RUN=1 its TestMain
// calls m.Run itself, as every TestMain did before testwait.Run: the harness's control. The check
// of run_callers_test.go allows that one call by this file's path (allowedRuns). With
// HANG_TEARDOWN=1 the test passes at once and the TestMain waits for ever after its tests instead,
// as a teardown that hangs does.
package hang

import (
	"flag"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testwait"
)

func TestMain(m *testing.M) {
	setup, err := time.ParseDuration(os.Getenv("HANG_SETUP"))
	if err != nil {
		fmt.Fprintf(os.Stderr, "hang: HANG_SETUP=%q: %v\n", os.Getenv("HANG_SETUP"), err)
		os.Exit(2)
	}
	time.Sleep(setup)
	fmt.Println("hang: setup done")
	var code int
	if os.Getenv("HANG_WITHOUT_RUN") == "1" {
		code = m.Run()
	} else {
		code = testwait.Run(m)
	}
	if os.Getenv("HANG_TEARDOWN") == "1" {
		fmt.Println("hang: teardown began")
		waitForEver()
	}
	os.Exit(code)
}

// TestHangs says it began and the -test.timeout go test's alarm counts, then waits for ever, so
// only that alarm or a signal ends the binary; under HANG_TEARDOWN=1 it passes at once.
func TestHangs(t *testing.T) {
	fmt.Printf("hang: TestHangs began under -test.timeout %s\n", flag.Lookup("test.timeout").Value)
	if os.Getenv("HANG_TEARDOWN") == "1" {
		return
	}
	waitForEver()
}

// waitForEver is the frame each stack dump of a hang names. It sleeps rather than blocks on a
// channel, which the runtime would end as a deadlock where no timer is armed.
func waitForEver() {
	for {
		time.Sleep(time.Hour)
	}
}
