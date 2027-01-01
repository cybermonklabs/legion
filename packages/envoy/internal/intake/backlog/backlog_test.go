package backlog_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"maps"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/backlog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/intake/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
)

func TestCountOutputFollowsTheProviderOfEachWorkLane(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	counts := backlog.ForQueues(&out, backlog.Listener, "PUBSUB://test-project/ci", "https://sqs.us-east-1.amazonaws.com/012345678901/other")
	at := time.Now().In(time.FixedZone("west", -7*60*60))
	counts.Record(backlog.Acknowledged, delivery.LaneCI, at)
	counts.Record(backlog.Acknowledged, delivery.LaneOther, at)
	dec := json.NewDecoder(&out)
	var line map[string]string
	if err := dec.Decode(&line); err != nil {
		t.Fatalf("missing record for the valid Pub/Sub address: %v", err)
	}
	if line["lane"] != "ci" || line["time"] != at.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("got %v, want the CI acknowledgement in UTC", line)
	}
	if err := dec.Decode(&line); err != io.EOF {
		t.Fatalf("Amazon uses native counts, got another record %v or error %v", line, err)
	}
}

type failFirstWrite struct {
	out    bytes.Buffer
	prefix int
	err    error
	tried  bool
}

func (w *failFirstWrite) Write(p []byte) (int, error) {
	if !w.tried {
		w.tried = true
		n, _ := w.out.Write(p[:w.prefix])
		return n, w.err
	}
	return w.out.Write(p)
}

// Not parallel: replaces the default logger.
func TestCountOutputRecoversAfterAWriteFailure(t *testing.T) {
	refused := errors.New("injected write refusal")
	for _, tc := range []struct {
		name   string
		prefix int
		err    error
	}{
		{name: "failed", err: refused},
		{name: "partially-written-with-error", prefix: 7, err: refused},
		{name: "short-without-error", prefix: 7},
		{name: "zero-without-error"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var warnings bytes.Buffer
			logtest.SetDefault(t, slog.NewJSONHandler(&warnings, nil))
			out := &failFirstWrite{prefix: tc.prefix, err: tc.err}
			counts := backlog.ForQueues(out, backlog.Resend, "pubsub://test-project/ci", "pubsub://test-project/other")
			at := time.Now().In(time.FixedZone("west", -7*60*60))
			later := at.Add(time.Minute)
			counts.Record(backlog.StoreStarted, delivery.LaneCI, at)
			counts.Record(backlog.NotStored, delivery.LaneCI, at)
			counts.Record(backlog.StoreStarted, delivery.LaneOther, later)

			lines := strings.Split(out.out.String(), "\n")
			if tc.prefix > 0 {
				if len(lines[0]) != tc.prefix {
					t.Fatalf("torn count must end on its own line, got %q", lines)
				}
				lines = lines[1:]
			}
			if len(lines) != 3 || lines[2] != "" {
				t.Fatalf("want two later count lines, got %q", lines)
			}
			want := []map[string]string{
				{"msg": "intake backlog count", "operation": "not_stored", "lane": "ci", "producer": "resend", "time": at.UTC().Format(time.RFC3339Nano)},
				{"msg": "intake backlog count", "operation": "store_started", "lane": "other", "producer": "resend", "time": later.UTC().Format(time.RFC3339Nano)},
			}
			for i, row := range want {
				var got map[string]string
				if err := json.Unmarshal([]byte(lines[i]), &got); err != nil || !maps.Equal(got, row) {
					t.Fatalf("count line %d = %q (%v), want %v", i+1, lines[i], err, row)
				}
			}

			wantErr := tc.err
			if wantErr == nil {
				wantErr = io.ErrShortWrite
			}
			logs := logtest.JSONLines(t, warnings.String())
			if len(logs) != 1 || logs[0]["msg"] != "intake backlog count write failed" || logs[0]["error"] != wantErr.Error() {
				t.Fatalf("want one diagnostic identifying %q, got %v", wantErr, logs)
			}
		})
	}
}
