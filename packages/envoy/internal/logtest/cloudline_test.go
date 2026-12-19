package logtest_test

import (
	"fmt"
	"runtime"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

// CloudLine reads each line of the head's captured stderr, every one of which
// logging.NewCloudHandler wrote, and refuses each line of the earlier build's, slog's text lines
// and the line in slog's own JSON keys, and each line made from the captured listening line by one
// change that leaves it out of the form.
func TestCloudLineReadsTheFormLoggingNewCloudHandlerWrites(t *testing.T) {
	t.Parallel()
	cloud := readFixture(t, "json.stderr")
	for raw := range strings.Lines(cloud) {
		raw = strings.TrimSuffix(raw, "\n")
		members, err := logtest.CloudLine(raw)
		if err != nil {
			t.Errorf("the head's line is refused: %v\n%s", err, raw)
			continue
		}
		if logtest.MemberText(members["severity"]) == "" || logtest.MemberText(members["message"]) == "" {
			t.Errorf("the head's line reads with no severity or message: %v", members)
		}
	}
	for raw := range strings.Lines(readFixture(t, "text.stderr")) {
		if members, err := logtest.CloudLine(strings.TrimSuffix(raw, "\n")); err == nil {
			t.Errorf("the earlier build's line reads as %v: %s", members, raw)
		}
	}

	listening := logtest.ServerLines(cloud)[3].Raw
	members, err := logtest.CloudLine(listening)
	if err != nil {
		t.Fatalf("the captured listening line is refused: %v\n%s", err, listening)
	}
	for name, want := range map[string]string{
		"severity": "INFO", "message": "dispatch: listening", "addr": "127.0.0.1:17491", "since_start_ms": "10740",
	} {
		if got := logtest.MemberText(members[name]); got != want {
			t.Errorf("the listening line's %s reads %q, want %q", name, got, want)
		}
	}
	if members["since_start_ms"].Kind() != '0' || logtest.MemberText(members["absent"]) != "" {
		t.Errorf("since_start_ms reads as a %v, and an absent member as %q; want a number and nothing", members["since_start_ms"].Kind(), logtest.MemberText(members["absent"]))
	}
	for _, near := range []struct{ what, old, new string }{
		{"its message written twice", `"addr":`, `"message":"127.0.0.1:17491","addr":`},
		{"its addr written twice", `"since_start_ms":`, `"addr":"127.0.0.2:17491","since_start_ms":`},
		{"a time not in UTC", `38.789902917Z"`, `38.789902917+01:00"`},
		{"a time not in RFC 3339", `"2026-12-18T23:34:38.789902917Z"`, `"2026-12-18 23:34:38"`},
		{"slog's own name of a level", `"severity":"INFO"`, `"severity":"WARN"`},
		{"no severity", `"severity":"INFO",`, ``},
		{"a message that is no string", `"message":"dispatch: listening"`, `"message":1`},
		{"msg beside message", `"addr":`, `"msg":"dispatch: listening","addr":`},
		{"level beside severity", `"addr":`, `"level":"INFO","addr":`},
		{"text after its object", `10740}`, `10740} {}`},
		{"no object", listening, `[` + listening + `]`},
	} {
		changed := strings.Replace(listening, near.old, near.new, 1)
		if changed == listening {
			t.Fatalf("%s: the captured listening line holds no %s: %s", near.what, near.old, listening)
		}
		if members, err := logtest.CloudLine(changed); err == nil {
			t.Errorf("the listening line with %s reads as %v: %s", near.what, members, changed)
		}
	}
}

// CloudLines reads a log of the head's lines in order, and fails the test, naming the line, and
// stops it on a log that holds a line not in the form or whose last line does not end.
func TestCloudLinesStopsTheTestAtALineNotInTheForm(t *testing.T) {
	t.Parallel()
	cloud := readFixture(t, "json.stderr")
	lines := logtest.CloudLines(t, cloud)
	if want := strings.Count(cloud, "\n"); len(lines) != want {
		t.Fatalf("read %d lines of the head's log, want %d", len(lines), want)
	}
	if got := logtest.MemberText(lines[3]["message"]); got != "dispatch: listening" {
		t.Errorf("the fourth line reads as %q, want the listening line", got)
	}
	for _, row := range []struct{ what, log, names string }{
		{"a line of the earlier build", cloud + strings.SplitAfter(readFixture(t, "text.stderr"), "\n")[0], "line 11 "},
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
