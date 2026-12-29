package telemetry_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
)

// workerEventsCase is the event store's case of the Legion daemon's worker lane: one message
// holding a worker event of every kind.
var workerEventsCase = filepath.Join("testdata", "one-record", "worker-events")

// contractsFixture is the path of name in packages/contracts/fixtures. The daemon's own tests
// write or read each file this test reads there: worker-events.json is the payload
// packages/daemon's TestWorkerEventsGolden builds as the daemon's outbox row of a worker event and
// writes, and dedupe-keys.json's outbox_keys rows are the keys packages/daemon's
// TestOutboxKeyAgreesWithTheSharedFixture checks against the daemon's key builders.
func contractsFixture(name string) string {
	return filepath.Join("..", "..", "..", "..", "contracts", "fixtures", name)
}

// workerKinds are the kinds of worker event the lane carries (REFERENCE.md,
// events.legion_worker_events): a case of every kind holds each of them.
var workerKinds = []string{"launch", "prompt", "prompt_result", "prompt_confirmed", "prompt_refused", "release", "end", "notice", "send_back", "tick"}

// The worker-events case publishes the message the daemon's outbox publishes for a worker row:
// through the listener's publish route, on the worker subject of the daemon's token
// (contracts.LegionWorkerSubject, which the daemon's notify.WorkerTopic is held to through
// fixtures/subject-project.json), under a timed outbox key (record.OutboxPublishKey, held to
// fixtures/dedupe-keys.json), with the daemon's payload, byte for byte as JSON, from its
// golden. So a change of the daemon's worker event that the case does not follow fails here, rather
// than the case testing a message the daemon no longer sends. The golden holds every kind of worker
// event, a fresh launch and a resumed one, and a sent result and a timed-out one.
//
// The controls are a golden whose events moved, a wrong topic, a renamed payload field, a
// foreign key, a legacy key without a timestamp, and a timestamp in a noncanonical form.
func TestTheWorkerEventsCaseIsTheMessageTheDaemonPublishes(t *testing.T) {
	t.Parallel()
	loaded, err := telemetrytest.LoadCase(workerEventsCase)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Publishes) != 1 {
		t.Fatalf("the worker-events case holds %d publishes, want the one message of the daemon's golden", len(loaded.Publishes))
	}
	publish := loaded.Publishes[0]
	golden, err := os.ReadFile(contractsFixture(filepath.Join("daemon-api", "worker-events.json")))
	if err != nil {
		t.Fatalf("read the daemon's worker-events golden: %v", err)
	}
	keyPrefix := daemonOutboxKeyPrefix(t)
	if drift := workerMessageDrift(publish, golden, keyPrefix); len(drift) > 0 {
		t.Errorf("the worker-events case is not the message the daemon publishes:\n%s", strings.Join(drift, "\n"))
	}

	moved := bytes.Replace(golden, []byte(`"delivery-2.send-1"`), []byte(`"delivery-2.send-2"`), 1)
	workers := publish
	workers.Topic += "s"
	renamed := publish
	renamed.Payload = bytes.Replace(publish.Payload, []byte(`"events"`), []byte(`"worker_events"`), 1)
	foreign := publish
	foreign.DedupeKey = "publish." + publish.DedupeKey
	legacy := publish
	legacy.DedupeKey = keyPrefix + "77"
	badTime := publish
	badTime.DedupeKey = legacy.DedupeKey + ":01"
	for name, control := range map[string]struct {
		publish telemetrytest.Publish
		golden  []byte
	}{
		"a golden whose events moved":   {publish, moved},
		"the topic ...workers":          {workers, golden},
		"the payload's events renamed":  {renamed, golden},
		"a key no daemon outbox writes": {foreign, golden},
		"an ID-only outbox key":         {legacy, golden},
		"a noncanonical creation time":  {badTime, golden},
	} {
		if bytes.Equal(control.golden, golden) && bytes.Equal(control.publish.Payload, publish.Payload) &&
			control.publish.Topic == publish.Topic && control.publish.DedupeKey == publish.DedupeKey {
			t.Errorf("control %q changed nothing, so its check proves nothing", name)
			continue
		}
		if drift := workerMessageDrift(control.publish, control.golden, keyPrefix); len(drift) == 0 {
			t.Errorf("control %q: the check found no drift", name)
		}
	}
}

// workerMessageDrift is each way publish is not the message the daemon's outbox publishes for a
// worker row whose payload is golden, with keyPrefix the daemon's outbox key before its row id;
// none for that message.
func workerMessageDrift(publish telemetrytest.Publish, golden []byte, keyPrefix string) []string {
	var drift []string
	if publish.Route != "listener-publish" {
		drift = append(drift, fmt.Sprintf("route %q, want listener-publish, the route the daemon's notify publisher posts to", publish.Route))
	}
	if want := contracts.LegionWorkerSubject("legion"); publish.Topic != want {
		drift = append(drift, fmt.Sprintf("topic %q, want %q, the worker subject of the daemon's token", publish.Topic, want))
	}
	suffix, found := strings.CutPrefix(publish.DedupeKey, keyPrefix)
	row, micros, timed := strings.Cut(suffix, ":")
	if !found || !timed || !positiveDecimal(row) || !positiveDecimal(micros) {
		drift = append(drift, fmt.Sprintf("dedupe key %q, want %s<row>:<created_at in microseconds>", publish.DedupeKey, keyPrefix))
	}
	var caseCompact, goldenCompact bytes.Buffer
	if err := json.Compact(&caseCompact, publish.Payload); err != nil {
		return append(drift, fmt.Sprintf("the case's payload is no JSON: %v", err))
	}
	if err := json.Compact(&goldenCompact, golden); err != nil {
		return append(drift, fmt.Sprintf("the golden is no JSON: %v", err))
	}
	if !bytes.Equal(caseCompact.Bytes(), goldenCompact.Bytes()) {
		drift = append(drift, fmt.Sprintf("payload %s, want the daemon's golden %s", caseCompact.Bytes(), goldenCompact.Bytes()))
	}
	var message struct {
		Events []struct {
			Kind    string `json:"kind"`
			Start   string `json:"start"`
			Outcome string `json:"outcome"`
		} `json:"events"`
	}
	if err := json.Unmarshal(golden, &message); err != nil {
		return append(drift, fmt.Sprintf("decode the golden: %v", err))
	}
	var held []string
	for _, event := range message.Events {
		held = append(held, event.Kind, event.Kind+" "+event.Start, event.Kind+" "+event.Outcome)
	}
	for _, want := range append(slices.Clone(workerKinds), "launch fresh", "launch resume", "prompt_result sent", "prompt_result timeout") {
		if !slices.Contains(held, want) {
			drift = append(drift, fmt.Sprintf("the golden holds no %s event, so the case does not hold every kind", want))
		}
	}
	return drift
}

// positiveDecimal reports whether text is the canonical decimal form of a positive int64.
func positiveDecimal(text string) bool {
	value, err := strconv.ParseInt(text, 10, 64)
	return err == nil && value > 0 && strconv.FormatInt(value, 10) == text
}

// daemonOutboxKeyPrefix reads the shared prefix from both forms in the fixture: the current
// publish key (row id and stored creation time) and the legacy key (row id alone).
func daemonOutboxKeyPrefix(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(contractsFixture("dedupe-keys.json"))
	if err != nil {
		t.Fatalf("read the dedupe-key fixture: %v", err)
	}
	var fixture struct {
		OutboxKeys []struct {
			Key                   string `json:"key"`
			DaemonRow             int64  `json:"daemon_row"`
			DaemonCreatedAtMicros int64  `json:"daemon_created_at_micros"`
		} `json:"outbox_keys"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the dedupe-key fixture: %v", err)
	}
	prefix := ""
	legacy, timed := false, false
	for _, row := range fixture.OutboxKeys {
		if row.DaemonRow <= 0 {
			continue
		}
		tail := strconv.FormatInt(row.DaemonRow, 10)
		if row.DaemonCreatedAtMicros == 0 {
			legacy = true
		} else {
			timed = true
			tail += ":" + strconv.FormatInt(row.DaemonCreatedAtMicros, 10)
		}
		head, ok := strings.CutSuffix(row.Key, tail)
		if !ok || head == "" || prefix != "" && head != prefix || !contracts.IsLegionOutboxKey(row.Key) {
			t.Fatalf("the fixture's key %q does not join the daemon prefix %q with %q", row.Key, prefix, tail)
		}
		prefix = head
	}
	if !legacy || !timed {
		t.Fatalf("the fixture does not cover both outbox key forms (legacy: %t, timed: %t)", legacy, timed)
	}
	return prefix
}
