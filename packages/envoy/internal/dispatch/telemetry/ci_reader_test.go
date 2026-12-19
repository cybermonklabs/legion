package telemetry_test

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/testnatsstream"
)

// The labels of the reader's two drop rules on its CI input (reader/redpanda-connect.yaml): the
// direct deliveries of Dispatch's intake kinds by their subject, and the repairs whose payload
// names one of those kinds.
const (
	dropKindsRule   = "drop_dispatch_kinds"
	dropRepairsRule = "drop_dispatch_kind_repairs"
)

// ciAckDeadline bounds the wait for clickhouse-ci to have every message of a case acknowledged: the
// reader acknowledges within a batch's 100 ms of a message, an insert's time aside, and the durable
// delivers an unacknowledged message again only after its 60 s wait, so a minute and a half is a
// message the reader takes and never acknowledges.
const ciAckDeadline = 90 * time.Second

// c-ci-repair's case (6) and ci-reader-binding's repair fixture, on the reader as it deploys: the
// case testdata/ci-reader publishes, on the CI lane, a check_run delivery and the workflow_job
// delivery of the same job beside it, then three repairs as INFRA-3663's intake publishes them
// (subject notifications.ci.<owner>.<repo>.repair, the repaired kind in the payload's kind), of
// kinds check_run, workflow_job and workflow_run. clickhouse-ci must then hold no message pending
// and none unacknowledged, its acknowledgement floor at the stream's last message, and events.bus
// must hold the workflow_job delivery and the workflow_job and workflow_run repairs, once each,
// and no byte of the check_run delivery or of its repair (the case's check, bus.sql).
//
// The controls run the same case on a store of their own, each with a copy of the shipped
// configuration that lacks a rule: a reader without either drop rule stores the check_run delivery
// and the check fails; a reader that filters by subject only (the repair rule taken out) stores the
// check_run repair, and not the check_run delivery, and the check fails.
func TestTheCIReaderDropsDispatchsKindsAndAcknowledgesThem(t *testing.T) {
	loaded, err := telemetrytest.LoadCase(filepath.Join("testdata", "ci-reader"))
	if err != nil {
		t.Fatal(err)
	}
	shipped := readCIDrops(t, loaded, telemetry.ReaderConfig)
	for _, failure := range shipped.failures {
		t.Error(failure)
	}
	t.Logf("the shipped reader: events.bus holds %d copies of the check_run delivery and %d of its repair", shipped.copies[shipped.checkRun], shipped.copies[shipped.checkRunRepair])

	bare := readCIDrops(t, loaded, readerConfigWithout(t, dropKindsRule, dropRepairsRule))
	if len(bare.failures) == 0 || bare.copies[bare.checkRun] == 0 {
		t.Errorf("control: a reader without the drop rules stores %d copies of the check_run delivery and fails %d checks, want the delivery stored and the check failed", bare.copies[bare.checkRun], len(bare.failures))
	}
	t.Logf("control: a reader without the drop rules fails: %s", strings.Join(bare.failures, "; "))

	bySubject := readCIDrops(t, loaded, readerConfigWithout(t, dropRepairsRule))
	if len(bySubject.failures) == 0 || bySubject.copies[bySubject.checkRunRepair] == 0 || bySubject.copies[bySubject.checkRun] != 0 {
		t.Errorf("control: a reader that filters by subject only stores %d copies of the check_run repair and %d of the check_run delivery, and fails %d checks; want the repair stored, the delivery dropped and the check failed",
			bySubject.copies[bySubject.checkRunRepair], bySubject.copies[bySubject.checkRun], len(bySubject.failures))
	}
	t.Logf("control: a reader that filters by subject only fails: %s", strings.Join(bySubject.failures, "; "))
}

// ciDrops is what one reader made of the case: each failure of its checks and of clickhouse-ci's
// acknowledgements; how many rows of events.bus hold each message the case published, by its
// source_event_id; and the ids of the case's check_run delivery and of its check_run repair.
type ciDrops struct {
	failures                 []string
	copies                   map[string]int
	checkRun, checkRunRepair string
}

// readCIDrops starts a store of its own whose reader runs on config, publishes each message of c
// once, waits until clickhouse-ci has every one acknowledged (at most ciAckDeadline), and answers
// what the reader made of them. A durable that still holds a message pending or unacknowledged, or
// whose floor is short of the stream's last message, is a failure. It stops its reader before it
// returns: on servers the next store shares, a reader still running would bind the durable the
// next store makes under the same name and take that store's messages through its own rules (Job
// ctb-rb-ex-ks7m6: the shipped reader, left running, took the bare control's check_run delivery
// and dropped it, so that control stored none).
func readCIDrops(t *testing.T, c telemetrytest.Case, config []byte) ciDrops {
	t.Helper()
	options := telemetrytest.EnvOptions()
	options.ReaderConfig = config
	store := telemetrytest.Start(t, options)
	store.Migrate(t)
	defer store.StopReader(t)
	store.GrantReaders(t)
	drops := ciDrops{copies: map[string]int{}}
	for _, sent := range c.PublishOnce(t, store, telemetrytest.Direct) {
		for _, message := range sent.Messages {
			var envelope struct {
				SourceEventID string `json:"source_event_id"`
				Payload       string `json:"payload"`
			}
			if err := json.Unmarshal(message.Data, &envelope); err != nil {
				t.Fatalf("a message of the case on %s is no envelope: %v", message.Subject, err)
			}
			var repaired struct {
				Kind string `json:"kind"`
			}
			kind := message.Subject[strings.LastIndexByte(message.Subject, '.')+1:]
			if kind == "repair" {
				if err := json.Unmarshal([]byte(envelope.Payload), &repaired); err != nil {
					t.Fatalf("repair %s holds no JSON payload: %v", envelope.SourceEventID, err)
				}
			}
			switch {
			case kind == "check_run":
				drops.checkRun = envelope.SourceEventID
			case kind == "repair" && repaired.Kind == "check_run":
				drops.checkRunRepair = envelope.SourceEventID
			}
			drops.copies[envelope.SourceEventID] = 0
		}
	}
	if drops.checkRun == "" || drops.checkRunRepair == "" {
		t.Fatalf("the case %s holds no check_run delivery (%q) or no check_run repair (%q), so it tests no drop", c.Dir, drops.checkRun, drops.checkRunRepair)
	}
	stream, err := store.JS.StreamInfo(testnatsstream.CIStream)
	if err != nil {
		t.Fatalf("read the CI stream: %v", err)
	}
	last := stream.State.LastSeq
	deadline := time.Now().Add(ciAckDeadline)
	for {
		info, err := store.JS.ConsumerInfo(testnatsstream.CIStream, testnatsstream.CIDurable)
		if err != nil {
			t.Fatalf("read %s: %v", testnatsstream.CIDurable, err)
		}
		if info.NumPending == 0 && info.NumAckPending == 0 && info.AckFloor.Stream >= last {
			break
		}
		if time.Now().After(deadline) {
			drops.failures = append(drops.failures, fmt.Sprintf("%s holds %d messages pending and %d unacknowledged %s after the case, its floor at %d of the stream's %d",
				testnatsstream.CIDurable, info.NumPending, info.NumAckPending, ciAckDeadline, info.AckFloor.Stream, last))
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	for id := range drops.copies {
		drops.copies[id] = count(t, store, "SELECT count() FROM events.bus WHERE stream = 'ENVOY_CI_EVENTS' AND JSONExtractString(body, 'source_event_id') = '"+id+"'")
	}
	for _, id := range []string{drops.checkRun, drops.checkRunRepair} {
		if drops.copies[id] != 0 {
			drops.failures = append(drops.failures, fmt.Sprintf("events.bus holds %d rows of %s", drops.copies[id], id))
		}
	}
	drops.failures = append(drops.failures, c.Failures(t, store, "after the case")...)
	return drops
}

// readerConfigWithout is the shipped reader configuration with each processor of its CI input
// labelled by one of labels taken out, failing t where the input holds no processor of a label, so
// a control can never run the shipped rule under another name.
func readerConfigWithout(t *testing.T, labels ...string) []byte {
	t.Helper()
	var root yaml.Node
	if err := yaml.Unmarshal(telemetry.ReaderConfig, &root); err != nil {
		t.Fatalf("the reader's configuration is not YAML: %v", err)
	}
	list := mappingValue(ciInput(t, &root), "processors")
	if list == nil {
		t.Fatal("the reader's CI input has no processors")
	}
	for _, label := range labels {
		kept := list.Content[:0:0]
		for _, processor := range list.Content {
			if value := mappingValue(processor, "label"); value == nil || value.Value != label {
				kept = append(kept, processor)
			}
		}
		if len(kept) == len(list.Content) {
			t.Fatalf("the reader's CI input holds no processor labelled %s", label)
		}
		list.Content = kept
	}
	out, err := yaml.Marshal(&root)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// ciInput is the input of the reader's broker that reads clickhouse-ci.
func ciInput(t *testing.T, root *yaml.Node) *yaml.Node {
	t.Helper()
	inputs := mappingValue(mappingValue(mappingValue(root.Content[0], "input"), "broker"), "inputs")
	if inputs == nil {
		t.Fatal("the reader's configuration holds no input.broker.inputs")
	}
	for _, input := range inputs.Content {
		if durable := mappingValue(mappingValue(input, "nats_jetstream"), "durable"); durable != nil && durable.Value == testnatsstream.CIDurable {
			return input
		}
	}
	t.Fatalf("the reader's configuration holds no input of %s", testnatsstream.CIDurable)
	return nil
}

// mappingValue is the value of key in the YAML mapping node, or nil.
func mappingValue(node *yaml.Node, key string) *yaml.Node {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i+1 < len(node.Content); i += 2 {
		if node.Content[i].Value == key {
			return node.Content[i+1]
		}
	}
	return nil
}
