package parttest

import (
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logtest"
)

const (
	// LogTextWords, LogTextNumber and LogTextRune mark the text of a message, which no log line may hold.
	LogTextWords  = "words-of-a-message-that-no-line-holds"
	LogTextNumber = "7316529480137.25"
	LogTextRune   = "Ж"
)

// LogTextUnreadable is an envelope that holds LogTextWords, and that does not decode for field.
func LogTextUnreadable(topic, field string) []byte {
	return LogTextUnreadableAs(id.New(), topic, field)
}

// LogTextUnreadableAs is LogTextUnreadable with the id of an event that the test chose.
func LogTextUnreadableAs(eventID, topic, field string) []byte {
	return fmt.Appendf(nil, `{"event_id":%q,"source":"agent","topic":%q,"payload_summary":%q,"payload":%q,%s}`,
		eventID, topic, LogTextWords, LogTextWords, field)
}

// CaptureLogs takes the lines of the process's default logger and its event lines. Both are the
// process's own, so its test runs alone.
func CaptureLogs(t *testing.T) (*cmdtest.LockedBuffer, *eventlinetest.Lines) {
	t.Helper()
	defaults := &cmdtest.LockedBuffer{}
	logtest.SetDefault(t, slog.NewJSONHandler(defaults, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return defaults, eventlinetest.Install(t, eventline.Listener, "log-text", time.Hour)
}

// RequireNoLogText fails the test for each line that holds a mark. logs has the text of each log under
// its name.
func RequireNoLogText(t *testing.T, logs map[string]string) {
	t.Helper()
	for log, text := range logs {
		for line := range strings.Lines(text) {
			for _, mark := range []string{LogTextWords, LogTextNumber, LogTextRune} {
				if strings.Contains(line, mark) {
					t.Errorf("the listener's %s holds %q of a message: %s", log, mark, line)
				}
			}
		}
	}
}
