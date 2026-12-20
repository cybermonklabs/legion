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

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// workerEventsCase is the event store's case of the Legion daemon's worker lane: one message
// holding a worker event of every kind.
var workerEventsCase = filepath.Join("testdata", "one-record", "worker-events")

// contractsFixture is the path of name in packages/contracts/fixtures. The daemon's own tests
// write or read each file this test reads there: worker-events.json is the payload
// packages/daemon's TestWorkerEventsGolden builds as the daemon's outbox row of a worker event and
// writes, and dedupe-keys.json's outbox_keys rows are the keys packages/daemon's
// TestOutboxKeyAgreesWithTheSharedFixture holds record.OutboxKey to.
func contractsFixture(name string) string {
	return filepath.Join("..", "..", "..", "..", "contracts", "fixtures", name)
}

// workerKinds are the kinds of worker event the lane carries (REFERENCE.md,
// events.legion_worker_events): a case of every kind holds each of them.
var workerKinds = []string{"launch", "prompt", "prompt_result", "prompt_confirmed", "prompt_refused", "release", "end"}

// The worker-events case publishes the message the daemon's outbox publishes for a worker row:
// through the listener's publish route, on the worker subject of the daemon's token
// (contracts.LegionWorkerSubject, which the daemon's notify.WorkerTopic is held to through
// fixtures/subject-project.json), under an outbox key of the daemon's form (record.OutboxKey, held
// to fixtures/dedupe-keys.json), with the daemon's own payload, byte for byte as JSON, from its
// golden. So a change of the daemon's worker event that the case does not follow fails here, rather
// than the case testing a message the daemon no longer sends. The golden holds every kind of worker
// event, a fresh launch and a resumed one, and a sent result and a timed-out one.
//
// The controls are the faults this test is for, each of which it must report: a golden whose
// events moved, the topic `...workers`, the payload's `events` renamed, and a key that is no
// outbox key of the daemon's.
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
	for name, control := range map[string]struct {
		publish telemetrytest.Publish
		golden  []byte
	}{
		"a golden whose events moved":   {publish, moved},
		"the topic ...workers":          {workers, golden},
		"the payload's events renamed":  {renamed, golden},
		"a key no daemon outbox writes": {foreign, golden},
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
	row, found := strings.CutPrefix(publish.DedupeKey, keyPrefix)
	if id, err := strconv.ParseInt(row, 10, 64); !found || err != nil || id <= 0 || strconv.FormatInt(id, 10) != row {
		drift = append(drift, fmt.Sprintf("dedupe key %q, want %s<row>, the daemon's outbox key", publish.DedupeKey, keyPrefix))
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

// daemonOutboxKeyPrefix is the daemon's outbox key before its row id, read from the outbox_keys
// rows of fixtures/dedupe-keys.json that name a row the daemon writes (daemon_row): each such key
// is record.OutboxKey of its row, the prefix and the row id in decimal.
func daemonOutboxKeyPrefix(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(contractsFixture("dedupe-keys.json"))
	if err != nil {
		t.Fatalf("read the dedupe-key fixture: %v", err)
	}
	var fixture struct {
		OutboxKeys []struct {
			Key       string `json:"key"`
			DaemonRow int64  `json:"daemon_row"`
		} `json:"outbox_keys"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the dedupe-key fixture: %v", err)
	}
	prefix := ""
	for _, row := range fixture.OutboxKeys {
		if row.DaemonRow <= 0 {
			continue
		}
		head, ok := strings.CutSuffix(row.Key, strconv.FormatInt(row.DaemonRow, 10))
		if !ok || head == "" || prefix != "" && head != prefix {
			t.Fatalf("the fixture's key %q of the daemon's row %d is no prefix before the row id, or another prefix than %q", row.Key, row.DaemonRow, prefix)
		}
		prefix = head
	}
	if prefix == "" || !contracts.IsLegionOutboxKey(prefix+"1") {
		t.Fatalf("the fixture names no key of a daemon row, or one the listener does not take for a daemon outbox key (%q)", prefix)
	}
	return prefix
}
