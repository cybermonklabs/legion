package backlog_test

import (
	"bytes"
	"encoding/json"
	"io"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/intake/backlog"
	"github.com/sjawhar/envoy/internal/intake/delivery"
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
