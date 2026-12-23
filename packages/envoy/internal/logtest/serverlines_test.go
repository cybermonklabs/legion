package logtest_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

// ServerLines reads every line of each captured form, and gives one line the same message and
// attributes in each: the access line a previous shared agent token authenticated, a WARN line in
// slog's forms and a WARNING line in the Cloud form.
func TestServerLinesReadsOneLineAlikeInEachForm(t *testing.T) {
	t.Parallel()
	const message = "dispatch: request authenticated with a previous shared agent token"
	for _, read := range []struct {
		name  string
		lines func(string) []logtest.Line
	}{
		{"ServerLines", logtest.ServerLines},
		{"ServerLinesEitherForm", logtest.ServerLinesEitherForm},
	} {
		for _, form := range []struct{ fixture, level string }{
			{"text.stderr", "WARN"},
			{"slog-json.stderr", "WARN"},
			{"json.stderr", "WARNING"},
		} {
			t.Run(read.name+"/"+form.fixture, func(t *testing.T) {
				t.Parallel()
				output := readFixture(t, form.fixture)
				lines := read.lines(output)
				if want := strings.Count(output, "\n"); len(lines) != want {
					t.Fatalf("read %d lines, want each of the %d lines", len(lines), want)
				}
				var authenticated []logtest.Line
				for _, line := range lines {
					if line.Message == message {
						authenticated = append(authenticated, line)
					}
				}
				if len(authenticated) != 1 {
					t.Fatalf("read %d lines of %q, want 1", len(authenticated), message)
				}
				line := authenticated[0]
				if line.Level != form.level {
					t.Errorf("the line's level reads %q, want %q", line.Level, form.level)
				}
				for name, want := range map[string]string{"entry": "2", "address": "127.0.0.1", "user_agent": "curl/8.14.1", "path": "/api/v1/whoami"} {
					if got, found := line.Field(name); !found || got != want {
						t.Errorf("the line's %s reads %q (found %t), want %q", name, got, found, want)
					}
				}
			})
		}
	}
}
