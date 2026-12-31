package kvwatch_test

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/kvwatch"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func jsonLogger(t *testing.T) (*slog.Logger, func() []map[string]any) {
	t.Helper()
	logs := &lockedBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	return logger, func() []map[string]any {
		var records []map[string]any
		for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
			if line == "" {
				continue
			}
			record := map[string]any{}
			if err := json.Unmarshal([]byte(line), &record); err != nil {
				t.Fatalf("decode a log record: %v (%s)", err, line)
			}
			records = append(records, record)
		}
		return records
	}
}

type lockedBuffer = logtest.Buffer

func record(t *testing.T, records []map[string]any, msg string) map[string]any {
	t.Helper()
	var found []map[string]any
	for _, r := range records {
		if r["msg"] == msg {
			found = append(found, r)
		}
	}
	if len(found) != 1 {
		t.Fatalf("want exactly one %q record, got %d of them in:\n%v", msg, len(found), records)
	}
	return found[0]
}

func TestAWarmUpLogsWhatItStreamedAndThatItCompleted(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	_, kv := bucket(t, uri)
	const (
		live    = 3
		markers = 4
	)
	for i := range live {
		if _, err := kv.Put(fmt.Sprintf("live-%d", i), []byte("1")); err != nil {
			t.Fatalf("put: %v", err)
		}
	}
	for i := range markers {
		key := fmt.Sprintf("gone-%d", i)
		if _, err := kv.Put(key, []byte("1")); err != nil {
			t.Fatalf("put %s: %v", key, err)
		}
		if err := kv.Delete(key); err != nil {
			t.Fatalf("delete %s: %v", key, err)
		}
	}

	logger, records := jsonLogger(t)
	into := newSeen()
	w := kvwatch.New("interest registry", kv, into, kvwatch.WithLogger(logger))
	t.Cleanup(w.Stop)
	w.Start()
	if err := w.WaitReady(testwait.Context(t)); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}

	line := record(t, records(), "interest registry cache warm-up")
	if line["level"] != "INFO" || line["outcome"] != "completed" {
		t.Fatalf("a completed warm-up logged level=%v outcome=%v, want INFO completed: %v", line["level"], line["outcome"], line)
	}
	if line["entries"] != float64(live) || line["delete_markers"] != float64(markers) {
		t.Fatalf("warm-up line entries=%v delete_markers=%v, want %d and %d: %v",
			line["entries"], line["delete_markers"], live, markers, line)
	}
	if line["bucket"] != kv.Bucket() {
		t.Fatalf("warm-up line bucket=%v, want %q", line["bucket"], kv.Bucket())
	}
	if _, ok := line["elapsed_ms"].(float64); !ok {
		t.Fatalf("warm-up line elapsed_ms=%v, want the milliseconds the scan took", line["elapsed_ms"])
	}
}
