package logtest_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/logtest"
)

// ServerLines reads every line of each captured form, and gives one line the same level, message
// and attributes in each: the access line a previous shared agent token authenticated, which
// slog's forms write at WARN and the Cloud form at WARNING, reads at WARNING in each.
func TestServerLinesReadsOneLineAlikeInEachForm(t *testing.T) {
	t.Parallel()
	const message = "dispatch: request authenticated with a previous shared agent token"
	for _, fixture := range []string{"text.stderr", "slog-json.stderr", "json.stderr"} {
		t.Run(fixture, func(t *testing.T) {
			t.Parallel()
			output := readFixture(t, fixture)
			lines := logtest.ServerLines(output)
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
			if line.Level != "WARNING" {
				t.Errorf("the line's level reads %q, want WARNING", line.Level)
			}
			for name, want := range map[string]string{"entry": "2", "address": "127.0.0.1", "user_agent": "curl/8.14.1", "path": "/api/v1/whoami"} {
				if got, found := line.Field(name); !found || got != want {
					t.Errorf("the line's %s reads %q (found %t), want %q", name, got, found, want)
				}
			}
		})
	}
}
