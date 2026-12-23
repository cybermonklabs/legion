package logtest_test

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

// readFixture is one captured stderr of the server under testdata. text.stderr is a local start of
// a build that writes as this tree does (cce63f5f): slog's text from the default logger, and one
// line in slog's JSON form from a writer with a handler of its own, the receipt logger's.
// json.stderr is a local start of a build every line of which logging.NewCloudHandler wrote
// (89e20bed). slog-json.stderr is text.stderr's two access lines, each line's record (its time,
// level, message and attributes) written through slog.NewJSONHandler(os.Stdout, nil).Handle by a
// throwaway program run with go run.
func readFixture(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// CloudLines reads a log of logging.NewCloudHandler's lines in order, and fails the test, naming
// the line, and stops it on a log that holds a line not in the form or whose last line does not end.
func TestCloudLinesStopsTheTestAtALineNotInTheForm(t *testing.T) {
	t.Parallel()
	cloud := readFixture(t, "json.stderr")
	lines := logtest.CloudLines(t, cloud)
	if want := strings.Count(cloud, "\n"); len(lines) != want {
		t.Fatalf("read %d lines of the Cloud form's log, want %d", len(lines), want)
	}
	if got := logtest.MemberText(lines[3]["message"]); got != "dispatch: listening" {
		t.Errorf("the fourth line reads as %q, want the listening line", got)
	}
	for _, row := range []struct{ what, log, names string }{
		{"a line of slog's text form", cloud + strings.SplitAfter(readFixture(t, "text.stderr"), "\n")[0], "line 11 "},
		{"a last line that does not end", strings.TrimSuffix(cloud, "\n"), "line 10 "},
	} {
		recorder := &stoppingTB{TB: t}
		done := make(chan struct{})
		go func() {
			defer close(done)
			logtest.CloudLines(recorder, row.log)
		}()
		<-done
		if !recorder.stopped || len(recorder.errors) != 1 || !strings.Contains(recorder.errors[0], row.names) {
			t.Errorf("%s: CloudLines stopped %t with %q, want it stopped naming %q", row.what, recorder.stopped, recorder.errors, row.names)
		}
	}
}

// stoppingTB records the failures a helper reports and ends the helper's goroutine at FailNow, as
// testing.T does, without failing the test that holds it.
type stoppingTB struct {
	testing.TB
	errors  []string
	stopped bool
}

func (s *stoppingTB) Helper() {}

func (s *stoppingTB) Errorf(format string, args ...any) {
	s.errors = append(s.errors, fmt.Sprintf(format, args...))
}

func (s *stoppingTB) FailNow() {
	s.stopped = true
	runtime.Goexit()
}
