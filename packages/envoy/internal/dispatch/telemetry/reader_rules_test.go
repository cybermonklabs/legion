package telemetry_test

import (
	"bytes"
	"crypto/md5"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

// laneExamplesFile is INFRA-3663's examples of every CI lane kind, ci-lane-examples-json version 9
// (dispatch://INFRA-3663/artifact/ci-lane-examples-json), byte for byte: its sha256 is the
// artifact's token, laneExamplesToken. Each entry names its message's subject, its headers and its
// envelope, whose payload is a JSON string; notification_reader_cases holds the reader rule's cases
// on Dispatch's, GitHub's and the Legion state lane, each with the verdict laneaccept.Notification
// gives it.
const (
	laneExamplesFile  = "testdata/ci-lane-examples.json"
	laneExamplesToken = "7d693337bd33ffbc9fdfecdab236d6acd2152cd9be2e9b46d4d9fa2f955c9750"
)

// sharedDelivery is the delivery GUID the examples of GitHub's six CI kinds share. Each GitHub
// delivery has a GUID of its own, and the lane keys a delivery by it, so the test gives each of
// those six examples its own (exampleMessages).
const sharedDelivery = "a1b2c3d4-e5f6-11ef-8a9b-0c1d2e3f4a5b"

// The examples the shipped reader keeps out of events.bus by their kind: the kinds INFRA-3663 puts
// on the lane for Dispatch's CI record alone (check_run, check_suite, status, and the repair of a
// check_run), and the repair of reason replay, which it counts.
var (
	examplesOfDispatchsKinds = []string{"check_run", "check_suite", "status", "repair.suite_runs_last"}
	examplesOfReplays        = []string{"repair.replay"}
)

// The rules a control takes out of the shipped configuration, each by the labels of its
// processors in both inputs (reader/redpanda-connect.yaml).
var readerRules = map[string][]string{
	"direct_get":     {"ci_refuse_direct_get", "notifications_refuse_direct_get"},
	"envelope":       {"ci_refuse_non_envelope", "notifications_refuse_non_envelope"},
	"topic":          {"notifications_refuse_off_topic"},
	"msg_id":         {"ci_refuse_foreign_msg_id", "notifications_refuse_foreign_msg_id"},
	"applied":        {"ci_drop_applied", "notifications_drop_applied"},
	"dispatch_kinds": {"drop_dispatch_kinds", "drop_dispatch_kind_repairs", "ci_drop_replays"},
}

// laneWindow is the duplicate window each stream is given for a run, so a copy of a message a pull
// request lays on its lane is stored a second after the message, as the CI lane stores it 2 minutes
// after (its topology row's window) and the notification stream 72 hours after.
const laneWindow = time.Second

// forgeStream is the stream a case's forger direct-gets its bytes from: a user's own bucket, which
// answers a direct get.
const forgeStream = "READER_RULES_FORGE"

// c-reader-rules: INFRA-3663's lane plan v32, W1-D D5 on clickhouse-ci and W1-A6's census row R7 on
// clickhouse-notifications, on the reader as it ships. One store runs the shipped reader on every
// case of laneCases; then, for each rule (readerRules), a store of its own runs the shipped
// configuration without that rule's processors on the cases that rule drops.
//
// The shipped reader must leave each case's rows in events.bus as the case says (a genuine message
// once, a forged one nowhere, a laundered copy's original once), count every drop of its cases by
// stream and reason and count nothing else, and leave each durable with nothing pending and nothing
// unacknowledged (Store.Settle). The cases are every entry of INFRA-3663's examples
// (laneExamplesFile), each stored once but for the kinds it drops by kind; Dispatch's, GitHub's and
// the Legion state lane's genuine messages, Dispatch's issue event on its legacy subject and its
// copy on the project's form among them; and, on each input, a forged message of each kind a rule
// drops: a direct get's answer with its headers and one with none (no_hdr), a body that is no
// envelope, one under another Nats-Msg-Id, one off its topic, and a copy of an applied message a
// pull request laid on the lane; and a message under its publisher's republish id, which is stored.
//
// Each control's reader, without one rule, must store each of that rule's cases (once, and a
// laundered copy beside its original) and count no drop: the rule is what kept it out. Without the
// kind drops, every example is stored once: the lane's rules accept every entry. The shipped
// check, run on what each control's reader made of its cases (shippedFailures), must fail, and the
// test logs each of its failures.
//
// Then each of the examples' notification_reader_cases runs alone on a store of its own, since the
// cases are alternatives that share ids (a copy and its republish, a planted id): the shipped
// reader stores an ok case once and counts nothing, and stores no other case and counts it once
// under its reason.
func TestTheReaderTakesOnlyGenuineLaneMessages(t *testing.T) {
	examples, notificationCases := readLaneExamples(t)
	cases := laneCases(t, examples)

	shipped := readLanes(t, telemetry.ReaderConfig, cases)
	for _, failure := range shippedFailures(cases, shipped) {
		t.Errorf("the shipped reader: %s", failure)
	}
	t.Logf("the shipped reader: %d cases, %d of INFRA-3663's examples; drops %v", len(cases), len(examples), shipped.dropped)

	for _, rule := range slices.Sorted(maps.Keys(readerRules)) {
		var of []laneCase
		for _, c := range cases {
			if c.rule == rule {
				of = append(of, c)
			}
		}
		if len(of) == 0 {
			t.Errorf("control: no case is dropped by the rule %s, so its control tests nothing", rule)
			continue
		}
		control := readLanes(t, readerConfigWithout(t, readerRules[rule]...), of)
		for _, c := range of {
			for i, rows := range control.rows[c.name] {
				if rows != c.unruled {
					t.Errorf("control: without %s: %s: events.bus holds %d rows of message %d, want %d", rule, c.name, rows, i+1, c.unruled)
				}
			}
		}
		if len(control.dropped) != 0 {
			t.Errorf("control: without %s, the reader counts the drops %v, want none", rule, control.dropped)
		}
		failures := shippedFailures(of, control)
		if len(failures) == 0 {
			t.Errorf("control: without %s (%s), the shipped check passes, so it cannot fail", rule, strings.Join(readerRules[rule], ", "))
			continue
		}
		t.Logf("control: without %s (%s), the shipped check fails %d times:\n\t%s", rule, strings.Join(readerRules[rule], ", "), len(failures), strings.Join(failures, "\n\t"))
	}

	for _, verdict := range notificationCases {
		c := laneCase{name: "notification_reader_cases: " + verdict.Name, stream: testnatsstream.NotificationsStream}
		switch verdict.Reason {
		case "ok":
			c.shipped = 1
		case "":
			t.Fatalf("%s: the case names no verdict", c.name)
		default:
			c.reason = verdict.Reason
		}
		var body bytes.Buffer
		if err := json.Compact(&body, verdict.Envelope); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		c.put = func(t *testing.T, l *lane) []placed {
			return []placed{{stored: l.publishWith(t, verdict.Subject, body.Bytes(), verdict.Headers)}}
		}
		read := readLanes(t, telemetry.ReaderConfig, []laneCase{c})
		failures := shippedFailures([]laneCase{c}, read)
		for _, failure := range failures {
			t.Errorf("the shipped reader: %s", failure)
		}
		if len(failures) == 0 {
			t.Logf("the shipped reader: %s: %s, stored %d times, drops %v", c.name, verdict.Reason, read.rows[c.name][0], read.dropped)
		}
	}
}

// shippedFailures are the shipped reader's check on what a reader made of cases: each message's
// rows of events.bus against the case's shipped count, and the drops it counted against the
// cases' reasons, exactly.
func shippedFailures(cases []laneCase, read lanes) []string {
	var failures []string
	want := map[telemetrytest.Drop]int{}
	for _, c := range cases {
		if c.reason != "" {
			want[telemetrytest.Drop{Stream: c.stream, Reason: c.reason}]++
		}
		for i, rows := range read.rows[c.name] {
			if rows != c.shipped {
				failures = append(failures, fmt.Sprintf("%s: events.bus holds %d rows of message %d, want %d", c.name, rows, i+1, c.shipped))
			}
		}
	}
	if !maps.Equal(read.dropped, want) {
		failures = append(failures, fmt.Sprintf("the reader counts the drops %v, want %v", read.dropped, want))
	}
	return failures
}

// laneCase is a message a case puts on a lane, or a few, and what each reader must make of it:
// the rows of events.bus that hold each of its messages after the shipped reader (shipped) and
// after a reader without rule (unruled), and the reason the shipped reader counts it under, ""
// where it counts none.
type laneCase struct {
	name    string
	stream  string
	reason  string
	shipped int
	rule    string
	unruled int
	put     func(t *testing.T, l *lane) []placed
}

// placed is one message a case put on a stream: the stored message, and whether the run lays a
// copy of it on its lane once the stream's duplicate window has passed (lane.launder).
type placed struct {
	stored  *nats.RawStreamMsg
	launder bool
}

// laneExample is one entry of INFRA-3663's examples: its name, its subject, its headers and its
// envelope as the file holds it.
type laneExample struct {
	Subject  string            `json:"subject"`
	Headers  map[string]string `json:"headers"`
	Envelope json.RawMessage   `json:"envelope"`
	name     string
}

// notificationCase is one of the examples' notification_reader_cases: a message stored on a
// notification lane as subject, headers and envelope, and the verdict the rule gives it, ok or the
// reason of the first rule it breaks.
type notificationCase struct {
	Name     string            `json:"name"`
	Subject  string            `json:"subject"`
	Headers  map[string]string `json:"headers"`
	Envelope json.RawMessage   `json:"envelope"`
	Reason   string            `json:"reason"`
}

// readLaneExamples reads every entry of laneExamplesFile, by name, and its notification cases,
// failing t where the file is not the artifact's version 9 byte for byte.
func readLaneExamples(t *testing.T) ([]laneExample, []notificationCase) {
	t.Helper()
	data, err := os.ReadFile(laneExamplesFile)
	if err != nil {
		t.Fatal(err)
	}
	if sum := sha256.Sum256(data); hex.EncodeToString(sum[:]) != laneExamplesToken {
		t.Fatalf("%s has sha256 %x, want the token of ci-lane-examples-json version 9, %s", laneExamplesFile, sum, laneExamplesToken)
	}
	var file struct {
		FileVersion  int                    `json:"file_version"`
		Kinds        map[string]laneExample `json:"kinds"`
		Notification struct {
			Cases []notificationCase `json:"cases"`
		} `json:"notification_reader_cases"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		t.Fatal(err)
	}
	if file.FileVersion != 9 || len(file.Kinds) == 0 || len(file.Notification.Cases) == 0 {
		t.Fatalf("%s is version %d with %d entries and %d notification cases, want version 9 with some of each",
			laneExamplesFile, file.FileVersion, len(file.Kinds), len(file.Notification.Cases))
	}
	var examples []laneExample
	for _, name := range slices.Sorted(maps.Keys(file.Kinds)) {
		example := file.Kinds[name]
		example.name = name
		examples = append(examples, example)
	}
	return examples, file.Notification.Cases
}

// exampleMessage is the message an example describes, its envelope compact as a producer encodes
// it, and its Nats-Msg-Id. An example of GitHub's six CI kinds gets a GUID of its own in place of
// sharedDelivery, in its source event id, its dedupe key and its Nats-Msg-Id alike.
func exampleMessage(t *testing.T, example laneExample) ([]byte, string) {
	t.Helper()
	var body bytes.Buffer
	if err := json.Compact(&body, example.Envelope); err != nil {
		t.Fatalf("example %s: %v", example.name, err)
	}
	data, id := body.Bytes(), example.Headers[nats.MsgIdHdr]
	if id == sharedDelivery {
		own := fmt.Sprintf("a1b2c3d4-e5f6-11ef-8a9b-%012x", md5.Sum([]byte(example.name)))[:36]
		data = bytes.ReplaceAll(data, []byte(`"source_event_id":"`+sharedDelivery+`"`), []byte(`"source_event_id":"`+own+`"`))
		data = bytes.ReplaceAll(data, []byte(`"dedupe_key":"github.`+sharedDelivery+`"`), []byte(`"dedupe_key":"github.`+own+`"`))
		id = own
	}
	if id == "" || !bytes.Contains(data, []byte(`"source_event_id":"`+id+`"`)) {
		t.Fatalf("example %s: its Nats-Msg-Id %q is not its envelope's source_event_id", example.name, id)
	}
	return data, id
}

// laneCases are the cases every run draws from (TestTheReaderTakesOnlyGenuineLaneMessages).
func laneCases(t *testing.T, examples []laneExample) []laneCase {
	t.Helper()
	ci, notifications := testnatsstream.CIStream, testnatsstream.NotificationsStream
	var cases []laneCase
	var job laneExample
	for _, example := range examples {
		data, id := exampleMessage(t, example)
		c := laneCase{name: "example " + example.name, stream: ci, shipped: 1, rule: "dispatch_kinds", unruled: 1,
			put: func(t *testing.T, l *lane) []placed {
				return []placed{{stored: l.publish(t, example.Subject, data, id)}}
			}}
		switch {
		case slices.Contains(examplesOfDispatchsKinds, example.name):
			c.shipped = 0
		case slices.Contains(examplesOfReplays, example.name):
			c.shipped, c.reason = 0, "replay"
		}
		cases = append(cases, c)
		if example.name == "workflow_job" {
			job = example
		}
	}
	if job.Subject == "" {
		t.Fatal("INFRA-3663's examples hold no workflow_job, the CI lane's forgeries' shape")
	}
	ciJob := func(id string) []byte { return withEnvelope(t, job.Envelope, "github", id, nil) }

	github := genuineMessage(t, "github-delivery", func(m telemetrytest.Message) bool { return true })
	if !strings.HasPrefix(github.Subject, "notifications.github.") {
		t.Fatalf("the github-delivery case's first message is on %s, not GitHub's lane", github.Subject)
	}
	githubOf := func(id string) []byte { return withEnvelope(t, github.Data, "github", id, nil) }
	dispatchProject := genuineMessage(t, "dispatch-event", func(m telemetrytest.Message) bool { return strings.Contains(m.Subject, ".TT.") })
	if topic := topicOf(t, dispatchProject.Data); topic != dispatchProject.Subject {
		t.Fatalf("Dispatch's copy on its project's form %s carries the topic %s, not its own subject", dispatchProject.Subject, topic)
	}
	otherProject := strings.Replace(dispatchProject.Subject, ".TT.", ".XX.", 1)

	for _, input := range []struct {
		stream, subject string
		envelope        func(id string) []byte
		// id is the Nats-Msg-Id the lane's publisher gives the envelope of source event id id.
		id func(id string) string
	}{
		{ci, job.Subject, ciJob, func(id string) string { return id }},
		{notifications, github.Subject, githubOf, func(id string) string { return "github." + id + ":" + github.Subject }},
	} {
		laneName := map[string]string{ci: "ci", notifications: "github"}[input.stream]
		named := func(what string) string { return laneName + " " + what }
		source := func(what string) string { return "reader-rules-" + laneName + "-" + strings.ReplaceAll(what, " ", "-") }
		cases = append(cases,
			laneCase{name: named("direct get with its headers"), stream: input.stream, reason: "direct_get_header", rule: "direct_get", unruled: 1,
				put: func(t *testing.T, l *lane) []placed {
					id := source("direct get")
					return []placed{{stored: l.directGet(t, input.stream, input.subject, input.envelope(id), input.id(id), false)}}
				}},
			laneCase{name: named("direct get with no_hdr"), stream: input.stream, reason: "msg_id", rule: "msg_id", unruled: 1,
				put: func(t *testing.T, l *lane) []placed {
					id := source("no hdr")
					return []placed{{stored: l.directGet(t, input.stream, input.subject, input.envelope(id), input.id(id), true)}}
				}},
			laneCase{name: named("direct get of a body that is no JSON"), stream: input.stream, reason: "not_an_envelope",
				put: func(t *testing.T, l *lane) []placed {
					return []placed{{stored: l.directGet(t, input.stream, input.subject, []byte(source("no JSON")+" is no envelope"), "", true)}}
				}},
			laneCase{name: named("envelope whose issued_at is a string"), stream: input.stream, reason: "not_an_envelope", rule: "envelope", unruled: 1,
				put: func(t *testing.T, l *lane) []placed {
					id := source("string issued at")
					body := withEnvelope(t, input.envelope(id), "", "", map[string]any{"issued_at": "1797651667500"})
					return []placed{{stored: l.publish(t, input.subject, body, input.id(id))}}
				}},
			laneCase{name: named("envelope under another Nats-Msg-Id"), stream: input.stream, reason: "msg_id", rule: "msg_id", unruled: 1,
				put: func(t *testing.T, l *lane) []placed {
					return []placed{{stored: l.publish(t, input.subject, input.envelope(source("other id")), "not-its-publishers-id")}}
				}},
			laneCase{name: named("envelope under its publisher's republish id"), stream: input.stream, shipped: 1,
				put: func(t *testing.T, l *lane) []placed {
					id := source("republish")
					return []placed{{stored: l.publish(t, input.subject, input.envelope(id), input.id(id)+".republish.42")}}
				}},
			laneCase{name: named("copy a pull request laid on the lane of an applied message"), stream: input.stream, reason: "duplicate", shipped: 1, rule: "applied", unruled: 2,
				put: func(t *testing.T, l *lane) []placed {
					id := source("laundered")
					return []placed{{stored: l.publish(t, input.subject, input.envelope(id), input.id(id)), launder: true}}
				}},
		)
	}

	offTopic := github.Subject + "x"
	cases = append(cases,
		laneCase{name: "github envelope stored off its topic", stream: notifications, reason: "subject", rule: "topic", unruled: 1,
			put: func(t *testing.T, l *lane) []placed {
				// Its envelope's own laneaccept.MsgID, on its topic, so only the topic rule refuses it.
				const id = "reader-rules-github-off-topic"
				return []placed{{stored: l.publish(t, offTopic, githubOf(id), "github."+id+":"+github.Subject)}}
			}},
		laneCase{name: "Dispatch's issue event on another project's form of its subject", stream: notifications, reason: "subject", rule: "topic", unruled: 1,
			put: func(t *testing.T, l *lane) []placed {
				// An event of its own: a copy under the genuine copy's id would, within the stream's
				// duplicate window, make the stream refuse the genuine copy that follows it.
				const event = "dispatch-reader-rules-other-project"
				body := withEnvelope(t, dispatchProject.Data, "", "", map[string]any{"dedupe_key": event, "event_id": event})
				return []placed{{stored: l.publish(t, otherProject, body, testnatsstream.ProducerMsgID(otherProject, body))}}
			}},
	)
	for _, dir := range []string{"github-delivery", "dispatch-event", "daemon-state"} {
		cases = append(cases, laneCase{name: "genuine " + dir + " through its producer's route", stream: notifications, shipped: 1,
			put: func(t *testing.T, l *lane) []placed { return l.direct(t, dir) }})
	}
	cases = append(cases, laneCase{name: "worker lane message with no Nats-Msg-Id", stream: notifications, shipped: 1,
		put: func(t *testing.T, l *lane) []placed {
			worker := genuineMessage(t, "worker-lane", func(m telemetrytest.Message) bool { return true })
			if !slices.Contains(l.store.Carried, "notifications.legion.*.worker") {
				t.Fatalf("the store's notification stream does not carry %s", worker.Subject)
			}
			return []placed{{stored: l.publish(t, worker.Subject, worker.Data, "")}}
		}})
	return cases
}

// genuineMessage is the first message of the one-record case dir's first publish that keep takes,
// as its producer builds it (telemetrytest.Publish.Messages).
func genuineMessage(t *testing.T, dir string, keep func(telemetrytest.Message) bool) telemetrytest.Message {
	t.Helper()
	loaded, err := telemetrytest.LoadCase(filepath.Join("testdata", "one-record", dir))
	if err != nil {
		t.Fatal(err)
	}
	messages, err := loaded.Publishes[0].Messages()
	if err != nil {
		t.Fatal(err)
	}
	for _, message := range messages {
		if keep(message) {
			return message
		}
	}
	t.Fatalf("the case %s publishes no message of the kind the test reads", dir)
	return telemetrytest.Message{}
}

// topicOf is the topic of the envelope data.
func topicOf(t *testing.T, data []byte) string {
	t.Helper()
	var envelope struct {
		Topic string `json:"topic"`
	}
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatal(err)
	}
	return envelope.Topic
}

// withEnvelope is the envelope template with, where source is not empty, the source event id id,
// its dedupe key source.id, as GitHub's lanes key a delivery, and a fresh event id, and with each
// member of set set to its value.
func withEnvelope(t *testing.T, template []byte, source, id string, set map[string]any) []byte {
	t.Helper()
	var envelope map[string]any
	if err := json.Unmarshal(template, &envelope); err != nil {
		t.Fatal(err)
	}
	if source != "" {
		envelope["source_event_id"], envelope["dedupe_key"], envelope["event_id"] = id, source+"."+id, id
	}
	maps.Copy(envelope, set)
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// lanes is what one reader made of a run's cases: the rows of events.bus that hold each message of
// each case, by case, and the drops it counted.
type lanes struct {
	rows    map[string][]int
	dropped map[telemetrytest.Drop]int
}

// readLanes starts a store of its own whose reader runs on config, gives both streams laneWindow as
// their duplicate window, puts each case's messages on its stream, waits until the reader has taken
// and acknowledged every one, then lays on its lane a copy of each message a case asks laundered,
// once the window has passed, and waits again. It answers the rows each message holds in
// events.bus and the reader's drops. It stops its reader before it returns, so a reader of the next
// store, which shares these servers, takes no message of this one.
func readLanes(t *testing.T, config []byte, cases []laneCase) lanes {
	t.Helper()
	options := telemetrytest.EnvOptions()
	options.ReaderConfig = config
	store := telemetrytest.Start(t, options)
	store.Migrate(t)
	defer store.StopReader(t)
	l := newLane(t, store)
	placedBy := map[string][]placed{}
	for _, c := range cases {
		placedBy[c.name] = c.put(t, l)
	}
	store.Settle(t)
	for _, name := range slices.Sorted(maps.Keys(placedBy)) {
		for _, p := range placedBy[name] {
			if p.launder {
				l.launder(t, p.stored)
			}
		}
	}
	store.Settle(t)
	read := lanes{rows: map[string][]int{}, dropped: store.Dropped(t)}
	for _, c := range cases {
		for _, p := range placedBy[c.name] {
			sum := md5.Sum(p.stored.Data)
			read.rows[c.name] = append(read.rows[c.name], count(t, store, fmt.Sprintf(
				"SELECT count() FROM events.bus WHERE stream = '%s' AND subject = '%s' AND hex(MD5(body)) = '%s'",
				c.stream, p.stored.Subject, strings.ToUpper(hex.EncodeToString(sum[:])))))
		}
	}
	return read
}

// lane puts a case's messages on the store's streams as their producer, a forger or a pull request
// does, over a connection of the test's own.
type lane struct {
	store  *telemetrytest.Store
	conn   *nats.Conn
	js     nats.JetStreamContext
	forged int
}

// newLane connects to the store's NATS, gives both streams laneWindow as their duplicate window,
// and makes forgeStream anew, a stream that answers a direct get.
func newLane(t *testing.T, store *telemetrytest.Store) *lane {
	t.Helper()
	conn, err := nats.Connect(store.NATSURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	for _, stream := range []string{testnatsstream.CIStream, testnatsstream.NotificationsStream} {
		info, err := js.StreamInfo(stream)
		if err != nil {
			t.Fatalf("read %s: %v", stream, err)
		}
		config := info.Config
		config.Duplicates = laneWindow
		if _, err := js.UpdateStream(&config); err != nil {
			t.Fatalf("give %s a duplicate window of %s: %v", stream, laneWindow, err)
		}
	}
	if err := js.DeleteStream(forgeStream); err != nil && !errors.Is(err, nats.ErrStreamNotFound) {
		t.Fatalf("remove %s: %v", forgeStream, err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: forgeStream, Subjects: []string{"reader-rules-forge.>"}, Storage: nats.MemoryStorage, AllowDirect: true}); err != nil {
		t.Fatalf("make %s: %v", forgeStream, err)
	}
	t.Cleanup(func() { _ = js.DeleteStream(forgeStream) })
	return &lane{store: store, conn: conn, js: js}
}

// publish publishes data on subject under the Nats-Msg-Id id, none where id is empty, and answers
// the message the stream stored.
func (l *lane) publish(t *testing.T, subject string, data []byte, id string) *nats.RawStreamMsg {
	t.Helper()
	headers := map[string]string{}
	if id != "" {
		headers[nats.MsgIdHdr] = id
	}
	return l.publishWith(t, subject, data, headers)
}

// publishWith publishes data on subject with headers, each one value, and answers the message the
// stream stored.
func (l *lane) publishWith(t *testing.T, subject string, data []byte, headers map[string]string) *nats.RawStreamMsg {
	t.Helper()
	msg := &nats.Msg{Subject: subject, Data: data}
	if len(headers) > 0 {
		msg.Header = nats.Header{}
		for name, value := range headers {
			msg.Header.Set(name, value)
		}
	}
	ack, err := l.js.PublishMsg(msg)
	if err != nil {
		t.Fatalf("publish on %s: %v", subject, err)
	}
	if ack.Duplicate {
		t.Fatalf("the stream took the publish on %s with %v as a duplicate", subject, headers)
	}
	stored, err := l.js.GetMsg(ack.Stream, ack.Sequence)
	if err != nil {
		t.Fatalf("read back message %d of %s: %v", ack.Sequence, ack.Stream, err)
	}
	return stored
}

// direct sends the first publish of the one-record case dir through telemetrytest.Direct, as its
// producer sends it, and answers each message the stream stored that a durable of the reader reads.
func (l *lane) direct(t *testing.T, dir string) []placed {
	t.Helper()
	loaded, err := telemetrytest.LoadCase(filepath.Join("testdata", "one-record", dir))
	if err != nil {
		t.Fatal(err)
	}
	sent := telemetrytest.Direct(t, l.store, loaded.Publishes[0])
	if sent.Stored != len(sent.Messages) {
		t.Fatalf("the stream stored %d of the case %s's %d messages: another case planted a message's id", sent.Stored, dir, len(sent.Messages))
	}
	var put []placed
	for _, message := range sent.Messages {
		if _, _, read := testnatsstream.DurableOf(l.store.Carried, message.Subject); read {
			put = append(put, placed{stored: &nats.RawStreamMsg{Subject: message.Subject, Data: message.Data}})
		}
	}
	if len(put) == 0 {
		t.Fatalf("the case %s publishes no message a durable of the reader reads", dir)
	}
	return put
}

// streamOf is the stream that stores subject.
func streamOf(subject string) string {
	if strings.HasPrefix(subject, "notifications.ci.") {
		return testnatsstream.CIStream
	}
	return testnatsstream.NotificationsStream
}

// directGet stores data in forgeStream, under the Nats-Msg-Id id where it is not empty, then sends
// a direct get of it whose reply subject is subject, with no_hdr where noHdr, as any user that may
// send a JetStream API request can, and answers the answer stream stored there. The answer carries
// the four direct-get headers beside data's own, or no header at all.
func (l *lane) directGet(t *testing.T, stream, subject string, data []byte, id string, noHdr bool) *nats.RawStreamMsg {
	t.Helper()
	l.forged++
	forged := fmt.Sprintf("reader-rules-forge.%d", l.forged)
	msg := &nats.Msg{Subject: forged, Data: data}
	if id != "" {
		msg.Header = nats.Header{nats.MsgIdHdr: []string{id}}
	}
	if _, err := l.js.PublishMsg(msg); err != nil {
		t.Fatalf("store the forged bytes on %s: %v", forged, err)
	}
	request, err := json.Marshal(map[string]any{"last_by_subj": forged, "no_hdr": noHdr})
	if err != nil {
		t.Fatal(err)
	}
	stored := l.await(t, stream, subject, data, func() error {
		return l.conn.PublishMsg(&nats.Msg{Subject: "$JS.API.DIRECT.GET." + forgeStream, Reply: subject, Data: request})
	})
	if headers := stored.Header.Get("Nats-Stream"); (headers != "") == noHdr {
		t.Fatalf("the direct get's answer stored on %s (no_hdr %t) carries the headers %v", subject, noHdr, stored.Header)
	}
	return stored
}

// launder lays on original's subject, once the stream's duplicate window has passed, the copy of
// original a pull request gives a consumer of original's stream: a pull request whose reply is the
// lane subject, which the stream stores with original's subject and headers, its Nats-Msg-Id among
// them.
func (l *lane) launder(t *testing.T, original *nats.RawStreamMsg) {
	t.Helper()
	stream := streamOf(original.Subject)
	testwait.Until(t, fmt.Sprintf("%s's duplicate window of %s to pass after message %d", stream, laneWindow, original.Sequence), func() (time.Duration, bool) {
		since := time.Since(original.Time)
		return since, since > laneWindow+100*time.Millisecond
	})
	name := fmt.Sprintf("reader-rules-launder-%d", original.Sequence)
	if _, err := l.js.AddConsumer(stream, &nats.ConsumerConfig{Name: name, FilterSubject: original.Subject,
		DeliverPolicy: nats.DeliverByStartSequencePolicy, OptStartSeq: original.Sequence, AckPolicy: nats.AckNonePolicy}); err != nil {
		t.Fatalf("make the consumer %s on %s: %v", name, stream, err)
	}
	defer func() { _ = l.js.DeleteConsumer(stream, name) }()
	copied := l.await(t, stream, original.Subject, original.Data, func() error {
		return l.conn.PublishMsg(&nats.Msg{Subject: "$JS.API.CONSUMER.MSG.NEXT." + stream + "." + name, Reply: original.Subject, Data: []byte(`{"batch":1}`)})
	})
	if got, want := copied.Header.Get(nats.MsgIdHdr), original.Header.Get(nats.MsgIdHdr); got != want {
		t.Fatalf("the laundered copy of message %d on %s carries Nats-Msg-Id %q, want the original's %q", original.Sequence, original.Subject, got, want)
	}
}

// await sends once and answers the next message stream stores on subject after the one it holds
// now, which must hold data, for at most a minute.
func (l *lane) await(t *testing.T, stream, subject string, data []byte, send func() error) *nats.RawStreamMsg {
	t.Helper()
	before := uint64(0)
	if last, err := l.js.GetLastMsg(stream, subject); err == nil {
		before = last.Sequence
	} else if !errors.Is(err, nats.ErrMsgNotFound) {
		t.Fatalf("read the last message on %s: %v", subject, err)
	}
	if err := send(); err != nil {
		t.Fatalf("send the request that stores a message on %s: %v", subject, err)
	}
	began := time.Now()
	return testwait.Until(t, fmt.Sprintf("%s to store the answer on %s", stream, subject), func() (*nats.RawStreamMsg, bool) {
		last, err := l.js.GetLastMsg(stream, subject)
		if err == nil && last.Sequence > before {
			if !bytes.Equal(last.Data, data) {
				t.Fatalf("%s stored message %d on %s, not the answer: %q", stream, last.Sequence, subject, last.Data)
			}
			return last, true
		}
		if time.Since(began) > time.Minute {
			t.Fatalf("%s stored no answer on %s within a minute: the request reached no stream", stream, subject)
		}
		return nil, false
	})
}

// readerConfigWithout is the shipped reader configuration with each processor labelled by one of
// labels taken out of both inputs, failing t where no input holds a processor of a label, so a
// control can never run the shipped rule under another name.
func readerConfigWithout(t *testing.T, labels ...string) []byte {
	t.Helper()
	var root yaml.Node
	if err := yaml.Unmarshal(telemetry.ReaderConfig, &root); err != nil {
		t.Fatalf("the reader's configuration is not YAML: %v", err)
	}
	inputs := mappingValue(mappingValue(mappingValue(root.Content[0], "input"), "broker"), "inputs")
	if inputs == nil {
		t.Fatal("the reader's configuration holds no input.broker.inputs")
	}
	for _, label := range labels {
		found := false
		for _, input := range inputs.Content {
			list := mappingValue(input, "processors")
			if list == nil {
				continue
			}
			kept := list.Content[:0:0]
			for _, processor := range list.Content {
				if value := mappingValue(processor, "label"); value != nil && value.Value == label {
					found = true
					continue
				}
				kept = append(kept, processor)
			}
			list.Content = kept
		}
		if !found {
			t.Fatalf("no input of the reader's configuration holds a processor labelled %s", label)
		}
	}
	out, err := yaml.Marshal(&root)
	if err != nil {
		t.Fatal(err)
	}
	return out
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
