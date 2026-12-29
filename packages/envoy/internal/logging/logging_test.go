package logging

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
)

func loggerEntry(t *testing.T, output *bytes.Buffer) map[string]any {
	t.Helper()
	raw := output.Bytes()
	if len(raw) == 0 || bytes.IndexByte(raw, '\n') != len(raw)-1 {
		t.Fatalf("log output = %q; want one newline-terminated JSON entry", raw)
	}
	var entry map[string]any
	if err := json.Unmarshal(raw, &entry); err != nil {
		t.Fatalf("log output = %q; decode: %v", raw, err)
	}
	return entry
}

func TestLoggerOutputsValidJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		level string
		write func(*Logger, string, ...slog.Attr)
	}{
		{"INFO", (*Logger).Info},
		{"WARN", (*Logger).Warn},
		{"ERROR", (*Logger).Error},
	} {
		t.Run(tc.level, func(t *testing.T) {
			var output bytes.Buffer
			tc.write(NewWithWriter("test-machine", &output), "test message", slog.String("key", "value"))
			entry := loggerEntry(t, &output)
			for key, want := range map[string]string{
				"machine_id": "test-machine", "level": tc.level, "msg": "test message", "key": "value",
			} {
				if entry[key] != want {
					t.Errorf("%s = %v; want %q", key, entry[key], want)
				}
			}
			ts, ok := entry["ts"].(string)
			if !ok {
				t.Fatalf("ts = %v; want a timestamp string", entry["ts"])
			}
			if _, err := time.Parse(time.RFC3339Nano, ts); err != nil {
				t.Errorf("ts = %q; want RFC 3339: %v", ts, err)
			}
		})
	}
}

func TestDeliveryLogIncludesDeliveryFields(t *testing.T) {
	t.Parallel()
	var output bytes.Buffer
	NewWithWriter("test-machine", &output).DeliveryLog(slog.LevelInfo, "delivery test", "session-123", "topic.test", "event-456", "delivered")
	entry := loggerEntry(t, &output)
	for key, want := range map[string]string{
		"machine_id": "test-machine", "session_id": "session-123", "topic": "topic.test",
		"event_id": "event-456", "delivery_status": "delivered",
	} {
		if entry[key] != want {
			t.Errorf("%s = %v; want %q", key, entry[key], want)
		}
	}
}

func TestLoggerWithInstanceStampsEveryLine(t *testing.T) {
	var buf byteLog
	logger := NewWithWriter("box-a", &buf, WithInstance("pod-1"))
	logger.Info("from the wrapper")
	logger.Slog().Info("from slog", slog.String("key", "value"))

	lines := bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n"))
	if len(lines) != 2 {
		t.Fatalf("want 2 lines, got %d:\n%s", len(lines), buf.String())
	}
	for i, want := range []string{"from the wrapper", "from slog"} {
		var logEntry map[string]any
		if err := json.Unmarshal(lines[i], &logEntry); err != nil {
			t.Fatalf("line %d is not valid JSON: %v\n%s", i, err, lines[i])
		}
		if logEntry["msg"] != want || logEntry["machine_id"] != "box-a" || logEntry["instance"] != "pod-1" {
			t.Errorf("line %d: want msg=%q machine_id=box-a instance=pod-1, got %s", i, want, lines[i])
		}
	}
}

// A logger built WithLevel writes lines from that level up, by both ways a line leaves it; one
// built with no level writes from INFO up.
func TestLoggerWithLevelWritesLinesFromThatLevel(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		opts []Option
		want []string
	}{
		{"no level", nil, []string{"info from the wrapper", "info from slog"}},
		{"WithLevel(DEBUG)", []Option{WithLevel(slog.LevelDebug)}, []string{"debug from the wrapper", "info from the wrapper", "debug from slog", "info from slog"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var buf byteLog
			logger := NewWithWriter("box-a", &buf, row.opts...)
			logger.LogEvent(slog.LevelDebug, "debug from the wrapper")
			logger.Info("info from the wrapper")
			logger.Slog().Debug("debug from slog")
			logger.Slog().Info("info from slog")

			var got []string
			for _, line := range bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n")) {
				var logEntry struct {
					Msg string `json:"msg"`
				}
				if err := json.Unmarshal(line, &logEntry); err != nil {
					t.Fatalf("line is not valid JSON: %v\n%s", err, line)
				}
				got = append(got, logEntry.Msg)
			}
			if !slices.Equal(got, row.want) {
				t.Errorf("the logger wrote %q, want %q:\n%s", got, row.want, buf.String())
			}
		})
	}
}

func cloudEntry(t *testing.T, record slog.Record) map[string]any {
	t.Helper()
	var buf byteLog
	if err := NewCloudHandler(&buf).Handle(context.Background(), record); err != nil {
		t.Fatalf("Handle: %v", err)
	}
	line := buf.Bytes()
	if bytes.IndexByte(line, '\n') != len(line)-1 {
		t.Fatalf("the handler wrote %q; want one line, ended by its newline", line)
	}
	var entry map[string]any
	if err := json.Unmarshal(line, &entry); err != nil {
		t.Fatalf("the handler's line is not one JSON object: %v\n%s", err, line)
	}
	return entry
}

func TestTheCloudHandlerWritesEachLevelAsItsSeverity(t *testing.T) {
	for _, row := range []struct {
		level slog.Level
		want  string
	}{
		{slog.LevelDebug, "DEBUG"},
		{slog.LevelInfo, "INFO"},
		{slog.LevelInfo + 2, "INFO"},
		{slog.LevelWarn, "WARNING"},
		{slog.LevelError, "ERROR"},
		{slog.LevelError + 4, "ERROR"},
	} {
		t.Run(row.level.String(), func(t *testing.T) {
			entry := cloudEntry(t, slog.NewRecord(time.Now(), row.level, "a line", 0))
			if entry["severity"] != row.want {
				t.Fatalf("severity = %v, want %s: %v", entry["severity"], row.want, entry)
			}
			if level, ok := entry[slog.LevelKey]; ok {
				t.Fatalf("the entry carries %s=%v beside its severity: %v", slog.LevelKey, level, entry)
			}
		})
	}
}

func TestTheCloudHandlerIsAtInfo(t *testing.T) {
	handler := NewCloudHandler(&logtest.Buffer{})
	if handler.Enabled(context.Background(), slog.LevelDebug) || !handler.Enabled(context.Background(), slog.LevelInfo) {
		t.Fatalf("Enabled(DEBUG) = %t, Enabled(INFO) = %t; want false and true",
			handler.Enabled(context.Background(), slog.LevelDebug), handler.Enabled(context.Background(), slog.LevelInfo))
	}
}

func TestTheCloudHandlerWritesMessageTimeAndDurationsAsCloudLoggingReadsThem(t *testing.T) {
	stamped := time.Date(2026, 11, 13, 9, 30, 15, 123456789, time.FixedZone("UTC+2", 2*60*60))
	record := slog.NewRecord(stamped, slog.LevelInfo, "broker reread rate", 0)
	record.AddAttrs(
		slog.Int("replicas", 3),
		slog.Duration("every", 90*time.Second),
		slog.String("name", "example/agent-secrets/demo-key"),
		slog.Group("wait", slog.Duration("budget", 1500*time.Millisecond)),
	)
	entry := cloudEntry(t, record)

	if entry["message"] != "broker reread rate" {
		t.Errorf("message = %v, want the record's message: %v", entry["message"], entry)
	}
	if msg, ok := entry[slog.MessageKey]; ok {
		t.Errorf("the entry carries %s=%v beside its message: %v", slog.MessageKey, msg, entry)
	}
	if want := "2026-11-13T07:30:15.123456789Z"; entry["time"] != want {
		t.Errorf("time = %v, want %s, the record's instant in UTC with its nanoseconds: %v", entry["time"], want, entry)
	}
	if entry["replicas"] != float64(3) || entry["name"] != "example/agent-secrets/demo-key" {
		t.Errorf("replicas = %v and name = %v, want 3 and the name, each a field of its own: %v", entry["replicas"], entry["name"], entry)
	}
	if entry["every"] != "1m30s" {
		t.Errorf("every = %v, want 1m30s: %v", entry["every"], entry)
	}
	if wait, ok := entry["wait"].(map[string]any); !ok || wait["budget"] != "1.5s" {
		t.Errorf("wait = %v, want a group whose budget is 1.5s: %v", entry["wait"], entry)
	}
}

// TestNewWithHandlerWritesThroughTheGivenHandler: a Logger built over a handler writes both its
// own calls and the records of its Slog through that handler, so over NewCloudHandler each line is
// that handler's form, with the machine id and the instance beside the message and the attribute,
// and with neither msg nor level.
func TestNewWithHandlerWritesThroughTheGivenHandler(t *testing.T) {
	var buf byteLog
	logger := NewWithHandler("ci-reconcile", NewCloudHandler(&buf), WithInstance("pod-1"))
	logger.Warn("from the wrapper", slog.String("key", "value"))
	logger.Slog().Info("from slog", slog.String("key", "value"))

	lines := bytes.Split(bytes.TrimSpace(buf.Bytes()), []byte("\n"))
	if len(lines) != 2 {
		t.Fatalf("want 2 lines, got %d:\n%s", len(lines), buf.String())
	}
	for i, want := range []struct{ severity, message string }{{"WARNING", "from the wrapper"}, {"INFO", "from slog"}} {
		var entry map[string]any
		if err := json.Unmarshal(lines[i], &entry); err != nil {
			t.Fatalf("line %d is not one JSON object: %v\n%s", i, err, lines[i])
		}
		if entry["severity"] != want.severity || entry["message"] != want.message || entry["machine_id"] != "ci-reconcile" ||
			entry["instance"] != "pod-1" || entry["key"] != "value" {
			t.Errorf("line %d: want severity=%s message=%q machine_id=ci-reconcile instance=pod-1 key=value, got %s",
				i, want.severity, want.message, lines[i])
		}
		if _, ok := entry["time"].(string); !ok {
			t.Errorf("line %d carries no time: %s", i, lines[i])
		}
		for _, key := range []string{slog.MessageKey, slog.LevelKey} {
			if value, ok := entry[key]; ok {
				t.Errorf("line %d carries %s=%v beside the handler's own keys: %s", i, key, value, lines[i])
			}
		}
	}
}
