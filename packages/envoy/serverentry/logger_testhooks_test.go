//go:build testhooks

package serverentry_test

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/serverentry"
)

func TestLoggerConstructor(t *testing.T) {
	redact := func(_ []string, attr slog.Attr) slog.Attr {
		if attr.Key == "token" {
			return slog.String("token", "REDACTED")
		}
		return attr
	}
	options := &slog.HandlerOptions{Level: slog.LevelWarn, ReplaceAttr: redact}
	before := slog.Default()

	t.Run("text", func(t *testing.T) {
		var out bytes.Buffer
		logger := serverentry.NewLogger(slog.NewTextHandler(&out, options))
		logger.Info("below the level", "token", "abc")
		logger.Warn("kept", "token", "abc", "repo", "r")
		got := out.String()
		if strings.Contains(got, "below the level") || strings.Contains(got, "abc") {
			t.Fatalf("text log %q holds a record below the level or an unreplaced attribute", got)
		}
		for _, want := range []string{"level=WARN", "msg=kept", "token=REDACTED", "repo=r"} {
			if !strings.Contains(got, want) {
				t.Fatalf("text log %q lacks %q", got, want)
			}
		}
		if strings.HasPrefix(strings.TrimSpace(got), "{") {
			t.Fatalf("text handler wrote JSON: %q", got)
		}
	})
	t.Run("json", func(t *testing.T) {
		var out bytes.Buffer
		logger := serverentry.NewLogger(slog.NewJSONHandler(&out, options))
		logger.Info("below the level", "token", "abc")
		logger.Error("kept", "token", "abc")
		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if len(lines) != 1 {
			t.Fatalf("JSON log %q holds %d records; want the one at or above the level", out.String(), len(lines))
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(lines[0]), &record); err != nil {
			t.Fatalf("JSON log line %q: %v", lines[0], err)
		}
		if record["level"] != "ERROR" || record["msg"] != "kept" || record["token"] != "REDACTED" {
			t.Fatalf("JSON record %v; want level ERROR, msg kept, token REDACTED", record)
		}
	})
	t.Run("handler kept", func(t *testing.T) {
		handler := slog.NewTextHandler(&bytes.Buffer{}, options)
		if got := serverentry.NewLogger(handler).Handler(); got != handler {
			t.Fatalf("the logger's handler is %T %p; want the handler passed in, %p", got, got, handler)
		}
	})
	t.Run("nil handler", func(t *testing.T) {
		if message := panicOf(func() { serverentry.NewLogger(nil) }); message == "" {
			t.Fatal("NewLogger(nil) returned; want a panic")
		}
	})
	if slog.Default() != before {
		t.Fatal("NewLogger replaced the process's default logger")
	}
}
