// Package listenerroute_test sends the event store's recorded cases through the real listener process
// and reads each one back out of ClickHouse.
package listenerroute_test

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerservertest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/topicmatch"
	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

var eventStoreCases = filepath.Join("..", "testdata", "one-record")

func eventStoreListenerCases(t *testing.T) []telemetrytest.Case {
	t.Helper()
	entries, err := os.ReadDir(eventStoreCases)
	if err != nil {
		t.Fatal(err)
	}
	var dirs []string
	for _, entry := range entries {
		if entry.IsDir() {
			dirs = append(dirs, filepath.Join(eventStoreCases, entry.Name()))
		}
	}
	if len(dirs) == 0 {
		t.Fatalf("%s holds no case; the test would pass on nothing", eventStoreCases)
	}
	var cases []telemetrytest.Case
	load := func(dir string) {
		loaded, err := telemetrytest.LoadCase(dir)
		if err != nil {
			t.Fatal(err)
		}
		if other := slices.DeleteFunc(slices.Clone(caseRoutes(loaded)), func(route string) bool { return slices.Contains(listenerRoutes, route) }); len(other) > 0 {
			t.Logf("%s: no listener route sends a publish of route %v; the telemetry package's one-record tests send it directly", filepath.Base(dir), other)
			return
		}
		cases = append(cases, loaded)
	}
	for _, dir := range dirs {
		load(dir)
	}
	if len(cases) != eventStoreParts {
		t.Fatalf("%d checked-in cases use the listener's routes, want %d: each part must run one checked-in case", len(cases), eventStoreParts)
	}
	named := os.Getenv("TELEMETRY_RIG_EVENTS")
	if named == "" {
		return cases
	}
	if !filepath.IsAbs(named) {
		t.Fatalf("TELEMETRY_RIG_EVENTS=%s is not absolute: this test runs in internal/dispatch/telemetry/listenerroute, not where the rig named it", named)
	}
	for _, dir := range dirs {
		if telemetrytest.SameCase(dir, named) {
			return cases
		}
	}
	load(named)
	return cases
}

var listenerRoutes = []string{"listener-publish", "github-webhook", "github-ci"}

var eventStoreChecks = map[string]func(*testing.T, *listenerSender, *telemetrytest.Store, telemetrytest.CaseCounts){
	filepath.Join(eventStoreCases, "ci-job"): func(t *testing.T, route *listenerSender, _ *telemetrytest.Store, _ telemetrytest.CaseCounts) {
		route.requireCILane(t)
	},
	filepath.Join(eventStoreCases, "daemon-state"): func(t *testing.T, route *listenerSender, store *telemetrytest.Store, counts telemetrytest.CaseCounts) {
		route.requireDaemonRoute(t, store)
		requireDaemonStateKeys(t, counts["legion_state_events"])
		route.requireIdempotencyControl(t, store)
		route.requireUncapturedRefused(t, store)
	},
	filepath.Join(eventStoreCases, "github-delivery"): func(t *testing.T, route *listenerSender, _ *telemetrytest.Store, _ telemetrytest.CaseCounts) {
		route.requireGitHubRedelivery(t)
	},
}

const eventStoreParts = 8

const githubWebhookSecret = "ci-route-secret"

// ciLaneSetting is the setting that the listener names in its log line.
const ciLaneSetting = "ENVOY_CI_LANE"

//nolint:paralleltest // a run that selects several parts against one server would have them clear each other's store; each Bazel target runs one part.
func TestOneRecordThroughTheListenerPart1(t *testing.T) {
	oneRecordThroughTheListener(t, 0)
}

//nolint:paralleltest // a run that selects several parts against one server would have them clear each other's store; each Bazel target runs one part.
func TestOneRecordThroughTheListenerPart2(t *testing.T) {
	oneRecordThroughTheListener(t, 1)
}

//nolint:paralleltest // a run that selects several parts against one server would have them clear each other's store; each Bazel target runs one part.
func TestOneRecordThroughTheListenerPart3(t *testing.T) {
	oneRecordThroughTheListener(t, 2)
}

//nolint:paralleltest // a run that selects several parts against one server would have them clear each other's store; each Bazel target runs one part.
func TestOneRecordThroughTheListenerPart4(t *testing.T) {
	oneRecordThroughTheListener(t, 3)
}

//nolint:paralleltest // a run that selects several parts against one server would have them clear each other's store; each Bazel target runs one part.
func TestOneRecordThroughTheListenerPart5(t *testing.T) {
	oneRecordThroughTheListener(t, 4)
}

//nolint:paralleltest // a run that selects several parts against one server would have them clear each other's store; each Bazel target runs one part.
func TestOneRecordThroughTheListenerPart6(t *testing.T) {
	oneRecordThroughTheListener(t, 5)
}

//nolint:paralleltest // a run that selects several parts against one server would have them clear each other's store; each Bazel target runs one part.
func TestOneRecordThroughTheListenerPart7(t *testing.T) {
	oneRecordThroughTheListener(t, 6)
}

//nolint:paralleltest // a run that selects several parts against one server would have them clear each other's store; each Bazel target runs one part.
func TestOneRecordThroughTheListenerPart8(t *testing.T) {
	oneRecordThroughTheListener(t, 7)
}

func oneRecordThroughTheListener(t *testing.T, part int) {
	cases := eventStoreListenerCases(t)
	if part < 0 || part >= eventStoreParts {
		t.Fatalf("part index %d selects no case: want an index from 0 to %d", part, eventStoreParts-1)
	}
	for dir := range eventStoreChecks {
		if !slices.ContainsFunc(cases, func(c telemetrytest.Case) bool { return c.Dir == dir }) {
			t.Fatalf("eventStoreChecks names %s, and no case there goes through the listener's routes", dir)
		}
	}
	store := telemetrytest.Start(t, telemetrytest.EnvOptions())
	store.Migrate(t)
	store.GrantReaders(t)
	listener := listenerservertest.Start(t, listenerservertest.WithNATSURL(store.NATSURL), listenerservertest.WithGitHubWebhook(githubWebhookSecret), listenerservertest.WithCILane(), listenerservertest.WithLongWaits())
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output())
		}
	})
	requireCIStreamAsFound(t, listener)
	route := &listenerSender{listener: listener}
	for index, loaded := range cases {
		if index%eventStoreParts != part {
			continue
		}
		ran := false
		t.Run(filepath.Base(loaded.Dir), func(t *testing.T) {
			ran = true
			counts := loaded.DeliverTwice(t, store, route.send)
			if check := eventStoreChecks[loaded.Dir]; check != nil {
				check(t, route, store, counts)
			}
		})
		if !ran {
			t.Errorf("part %d did not run selected case %s: check -test.run and -test.skip filters", part+1, filepath.Base(loaded.Dir))
		}
	}
}

func requireDaemonStateKeys(t *testing.T, state telemetrytest.TableCounts) {
	t.Helper()
	t.Logf("daemon-state through the listener: events.legion_state_events: %d owner ids, %d keyed on the envelope's event_id, %d on the content", state.Owners, state.Envelope, state.Content)
	if state.Owners == 0 || state.Envelope != state.Owners {
		t.Errorf("control: the daemon's events keyed on the envelope's event_id count %d, want the %d owner ids, once each: the route answers a daemon message's second send of the same bytes a duplicate, so the stream holds one envelope of it, and a count of none reads nothing", state.Envelope, state.Owners)
	}
	if state.Content == 0 || state.Content >= state.Owners {
		t.Errorf("control: the daemon's events keyed on their content count %d, want more than none and fewer than the %d owner ids: the case's events of one content and two seqs", state.Content, state.Owners)
	}
}

func caseRoutes(c telemetrytest.Case) []string {
	routes := make([]string, 0, len(c.Publishes))
	for _, publish := range c.Publishes {
		routes = append(routes, publish.Route)
	}
	return routes
}

type listenerSender struct {
	listener *listenerservertest.Server
	sends    []routedSend
}

type routedSend struct {
	path      string
	at        time.Time
	duplicate bool
	ciResult  string
	stored    int
	envelopes []contracts.Envelope
	msgIDs    []string
	stamped   *contracts.EnvelopeSender
	stateRows int
}

func (l *listenerSender) send(t testing.TB, s *telemetrytest.Store, publish telemetrytest.Publish) telemetrytest.Sent {
	t.Helper()
	planned, err := publish.Messages()
	if err != nil {
		t.Fatalf("%s: %v", publish.Path, err)
	}
	var subjects []string
	for _, message := range planned {
		if !slices.Contains(subjects, message.Subject) {
			subjects = append(subjects, message.Subject)
		}
	}
	record := routedSend{path: filepath.Join(filepath.Base(filepath.Dir(publish.Path)), filepath.Base(publish.Path)), at: time.Now(), stateRows: -1}
	if project := stateProject(publish); project != "" {
		record.stateRows = storeCount(t, s, "SELECT count() FROM events.legion_state_events FINAL WHERE project = "+clickHouseString(project))
	}
	before := streamCountOn(t, s.JS, subjects)
	var sequence uint64
	switch publish.Route {
	case "listener-publish":
		record.duplicate, record.stamped = l.publish(t, publish)
	case "github-webhook":
		record.duplicate = l.deliver(t, publish, len(subjects))
	case "github-ci":
		record.ciResult, sequence = l.deliverCI(t, publish)
		record.duplicate = record.ciResult == "duplicate"
	default:
		t.Fatalf("%s: the listener serves no route %s", publish.Path, publish.Route)
	}
	after := streamCountOn(t, s.JS, subjects)
	var earlier *routedSend
	if record.duplicate && sequence == 0 {
		if earlier = l.storedSendOf(record.path); earlier == nil || len(earlier.msgIDs) != len(subjects) {
			t.Fatalf("%s: %s answered duplicate, and no earlier send of it stored a message on each of %v", record.path, publish.Route, subjects)
		}
	}
	var sent telemetrytest.Sent
	for i, subject := range subjects {
		sent.Stored += int(after[subject] - before[subject])
		var held *natsgo.RawStreamMsg
		var err error
		switch {
		case sequence != 0:
			held, err = s.JS.GetMsg(streamOf(subject), sequence)
		case earlier != nil:
			held, err = heldUnder(t, s.JS, subject, earlier.msgIDs[i])
		default:
			held, err = s.JS.GetLastMsg(streamOf(subject), subject)
		}
		if err != nil {
			t.Fatalf("%s: read back the message on %s (sequence %d, 0 for the last or a duplicate's): %v", record.path, subject, sequence, err)
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(held.Data, &envelope); err != nil {
			t.Fatalf("%s: the message on %s is no envelope: %v", record.path, subject, err)
		}
		sent.Messages = append(sent.Messages, telemetrytest.Message{Subject: subject, Data: held.Data})
		record.envelopes = append(record.envelopes, envelope)
		record.msgIDs = append(record.msgIDs, held.Header.Get(natsgo.MsgIdHdr))
	}
	sent.Duplicate, record.stored = record.duplicate, sent.Stored
	if record.duplicate != (sent.Stored == 0) {
		t.Errorf("%s: %s answered duplicate %t, and the stream stored %d messages for it: a duplicate stores none, and only a duplicate", record.path, publish.Route, record.duplicate, sent.Stored)
	}
	t.Logf("%s: %s answered 200, duplicate %t; the stream stored %d on %v; event ids %v", record.path, publish.Route, record.duplicate, sent.Stored, subjects, eventIDs(record.envelopes))
	l.sends = append(l.sends, record)
	return sent
}

func stateProject(publish telemetrytest.Publish) string {
	if publish.Route != "listener-publish" || !topicmatch.SubjectContains("notifications.legion.*.state", publish.Topic) {
		return ""
	}
	var payload struct {
		Project string `json:"project"`
	}
	_ = json.Unmarshal(publish.Payload, &payload)
	return payload.Project
}

func publishRequest(t testing.TB, publish telemetrytest.Publish, idempotencyKey string) string {
	t.Helper()
	var payload bytes.Buffer
	if err := json.Compact(&payload, publish.Payload); err != nil {
		t.Fatalf("%s: the payload: %v", publish.Path, err)
	}
	text := payload.String()
	request := listenerwire.PublishRequest{
		MessageBody: listenerwire.MessageBody{Message: publish.Message, Payload: &text, DedupeKey: publish.DedupeKey, Handoff: new(false)},
		Topic:       publish.Topic,
		Keep:        new(false),
	}
	if idempotencyKey != "" {
		request.DedupeKey, request.IdempotencyKey = "", idempotencyKey
	}
	body, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func (l *listenerSender) postPublish(t testing.TB, body string) (int, string) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, l.listener.URL+"/v1/messages/publish", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+listenerservertest.SharedToken)
	request.Header.Set("Content-Type", "application/json")
	return doRequest(t, request)
}

func doRequest(t testing.TB, request *http.Request) (int, string) {
	t.Helper()
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("%s %s: %v", request.Method, request.URL.Path, err)
	}
	defer func() { _ = response.Body.Close() }()
	var answer bytes.Buffer
	if _, err := answer.ReadFrom(response.Body); err != nil {
		t.Fatalf("%s %s: read the answer: %v", request.Method, request.URL.Path, err)
	}
	return response.StatusCode, answer.String()
}

func (l *listenerSender) publish(t testing.TB, publish telemetrytest.Publish) (bool, *contracts.EnvelopeSender) {
	t.Helper()
	status, answer := l.postPublish(t, publishRequest(t, publish, ""))
	if status != http.StatusOK {
		t.Fatalf("%s: POST /v1/messages/publish answered %d %s, want 200", publish.Path, status, answer)
	}
	var accepted listenerwire.PublishResponse
	if err := json.Unmarshal([]byte(answer), &accepted); err != nil {
		t.Fatalf("%s: POST /v1/messages/publish answered %s: %v", publish.Path, answer, err)
	}
	return accepted.Duplicate, accepted.Sender
}

var githubPublishedLine = regexp.MustCompile(`github published delivery=\\?"([^"\\]*)\\?" .*topic=(\S+) .*result=(\w+)`)

func (l *listenerSender) deliver(t testing.TB, publish telemetrytest.Publish, topics int) bool {
	t.Helper()
	var event string
	if err := json.Unmarshal(publish.Event, &event); err != nil {
		t.Fatalf("%s: the event name: %v", publish.Path, err)
	}
	if publish.Trigger != "" && publish.Trigger != "@legion" {
		t.Fatalf("%s: the case's mention trigger %q is not the listener's @legion", publish.Path, publish.Trigger)
	}
	var body bytes.Buffer
	if err := json.Compact(&body, publish.Body); err != nil {
		t.Fatalf("%s: the body: %v", publish.Path, err)
	}
	mark := l.postGitHub(t, publish.Path, event, publish.Delivery, body.Bytes())
	results := testwait.Until(t, fmt.Sprintf("the listener to log a github published line for each of the %d topics of delivery %s", topics, publish.Delivery), func() ([]string, bool) {
		var results []string
		for line := range strings.SplitSeq(l.listener.Output()[mark:], "\n") {
			if match := githubPublishedLine.FindStringSubmatch(line); match != nil && match[1] == publish.Delivery {
				results = append(results, match[2]+" "+match[3])
			}
		}
		return results, len(results) >= topics
	})
	duplicates := 0
	for _, result := range results {
		if strings.HasSuffix(result, " duplicate") {
			duplicates++
		}
	}
	if duplicates != 0 && duplicates != len(results) {
		t.Fatalf("%s: the stream answered %v for the delivery's topics: some stored and some a duplicate", publish.Path, results)
	}
	return duplicates == len(results)
}

func (l *listenerSender) postGitHub(t testing.TB, path, event, delivery string, body []byte) int {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(githubWebhookSecret))
	mac.Write(body)
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodPost, l.listener.URL+"/webhook/github", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-GitHub-Delivery", delivery)
	request.Header.Set("X-GitHub-Event", event)
	request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	mark := len(l.listener.Output())
	if status, answer := doRequest(t, request); status != http.StatusOK {
		t.Fatalf("%s: the %s delivery %s answered %d %q, want 200", path, event, delivery, status, answer)
	}
	return mark
}

var ciLaneLine = regexp.MustCompile(`github ci lane (\w+) delivery=\\?"([^"\\]*)\\?" target_id=\\?"[^"\\]*\\?" subject=(\S+) sequence=(\d+)`)

func (l *listenerSender) deliverCI(t testing.TB, publish telemetrytest.Publish) (string, uint64) {
	t.Helper()
	event, err := publish.CIEvent()
	if err != nil {
		t.Fatalf("%s: %v", publish.Path, err)
	}
	body, err := publish.CIBody()
	if err != nil {
		t.Fatalf("%s: %v", publish.Path, err)
	}
	mark := l.postGitHub(t, publish.Path, event, publish.Delivery, body)
	var line []string
	testwait.Eventually(t, "the listener's CI lane to log its line for delivery "+publish.Delivery, func() bool {
		for text := range strings.SplitSeq(l.listener.Output()[mark:], "\n") {
			if match := ciLaneLine.FindStringSubmatch(text); match != nil && match[2] == publish.Delivery {
				line = match
				return true
			}
		}
		return false
	})
	result := line[1]
	sequence, err := strconv.ParseUint(line[4], 10, 64)
	if err != nil || sequence == 0 {
		t.Fatalf("%s: the CI lane's line names sequence %q: %v", publish.Path, line[4], err)
	}
	if result == "marker" && publish.Marker == "" || result == "stored" && publish.Marker != "" {
		t.Errorf("%s: the CI lane %s the delivery of %d bytes, and the case says marker %q", publish.Path, result, len(body), publish.Marker)
	}
	return result, sequence
}

func streamOf(subject string) string {
	if topicmatch.SubjectContains(topology.CIEventsSubjects, subject) {
		return topology.CIEventsStream
	}
	return consumernames.NotificationStream
}

func streamCountOn(t testing.TB, js natsgo.JetStreamContext, subjects []string) map[string]uint64 {
	t.Helper()
	stored := map[string]uint64{}
	for _, subject := range subjects {
		info, err := js.StreamInfo(streamOf(subject), &natsgo.StreamInfoRequest{SubjectsFilter: subject})
		if err != nil {
			t.Fatalf("read %s's messages on %s: %v", streamOf(subject), subject, err)
		}
		stored[subject] = info.State.Subjects[subject]
	}
	return stored
}

func (l *listenerSender) sendsOf(path string) []routedSend {
	var sends []routedSend
	for _, send := range l.sends {
		if send.path == path {
			sends = append(sends, send)
		}
	}
	return sends
}

func (l *listenerSender) storedSendOf(path string) *routedSend {
	for i := range l.sends {
		if l.sends[i].path == path && !l.sends[i].duplicate {
			return &l.sends[i]
		}
	}
	return nil
}

func heldUnder(t testing.TB, js natsgo.JetStreamContext, subject, msgID string) (*natsgo.RawStreamMsg, error) {
	t.Helper()
	if msgID == "" {
		return nil, fmt.Errorf("the earlier send's copy on %s carries no Nats-Msg-Id, so no duplicate names it", subject)
	}
	for _, message := range streamMessages(t, js, streamOf(subject)) {
		if message.Subject == subject && message.Header.Get(natsgo.MsgIdHdr) == msgID {
			return message, nil
		}
	}
	return nil, fmt.Errorf("the stream holds no message on %s under Nats-Msg-Id %q", subject, msgID)
}

func (l *listenerSender) requireDaemonRoute(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	const subject, key = "notifications.legion.lg.state", "legion-outbox:31:1767225600000000"
	sends := l.sendsOf(filepath.Join("daemon-state", "01-three-events.json"))
	if len(sends) != 2 {
		t.Fatalf("daemon-state's state message went through the listener %d times, want twice", len(sends))
	}
	for i, send := range sends {
		t.Logf("daemon-state/01-three-events.json, send %d: POST /v1/messages/publish answered duplicate %t, stored %d, event id %v, stamped sender %+v", i+1, send.duplicate, send.stored, eventIDs(send.envelopes), send.stamped)
	}
	first, second := sends[0], sends[1]
	if first.duplicate || first.stored != 1 || len(first.envelopes) != 1 {
		t.Fatalf("daemon-state/01-three-events.json, send 1: answered duplicate %t and stored %d of %d envelopes, want duplicate false and one stored", first.duplicate, first.stored, len(first.envelopes))
	}
	if !second.duplicate || second.stored != 0 {
		t.Errorf("daemon-state/01-three-events.json, send 2: answered duplicate %t and stored %d, want a duplicate that stores none: the same bytes under %s are the message the first send stored", second.duplicate, second.stored, key)
	} else if len(second.envelopes) != 1 || second.envelopes[0].EventID != first.envelopes[0].EventID {
		t.Errorf("daemon-state/01-three-events.json, send 2: the duplicate names the stored envelopes %v, want the first send's %s", eventIDs(second.envelopes), first.envelopes[0].EventID)
	}
	type heldCopy struct {
		envelope contracts.Envelope
		msgID    string
	}
	var held []heldCopy
	for _, message := range streamMessages(t, store.JS, consumernames.NotificationStream) {
		var envelope contracts.Envelope
		if json.Unmarshal(message.Data, &envelope) == nil && message.Subject == subject && envelope.DedupeKey == key {
			held = append(held, heldCopy{envelope: envelope, msgID: message.Header.Get(natsgo.MsgIdHdr)})
		}
	}
	if len(held) != 1 {
		t.Fatalf("the stream holds %d envelopes under the daemon's dedupe key %s, want the first send's one", len(held), key)
	}
	stored := held[0]
	if stored.envelope.EventID != first.envelopes[0].EventID {
		t.Errorf("the stream holds envelope %s under %s, want the first send's, %s", stored.envelope.EventID, key, first.envelopes[0].EventID)
	}
	if !reflect.DeepEqual(stored.envelope.Sender, first.stamped) {
		t.Errorf("the stored envelope %s carries sender %+v, want the sender the first send's route stamped, %+v", stored.envelope.EventID, stored.envelope.Sender, first.stamped)
	}
	if want := envoybustest.ForwardMsgID(envoybustest.MsgIDKey(stored.envelope).String(), subject); stored.msgID != want || !strings.HasPrefix(stored.msgID, key+"#") {
		t.Errorf("the stored envelope %s is under Nats-Msg-Id %q, want %q: its key, a hash of its content and its subject", stored.envelope.EventID, stored.msgID, want)
	}
	t.Logf("the stream holds envelope %s under %s, Nats-Msg-Id %s: source %q, which the route gave it, and sender %+v, the one the route stamped", stored.envelope.EventID, key, stored.msgID, stored.envelope.Source, stored.envelope.Sender)
	seq10 := l.sendsOf(filepath.Join("daemon-state", "02-same-content-new-seq.json"))
	if len(seq10) != 2 {
		t.Fatalf("daemon-state's message of one content and a new seq went through the listener %d times, want twice", len(seq10))
	}
	after := storeCount(t, store, "SELECT count() FROM events.legion_state_events FINAL WHERE project = 'LG'")
	t.Logf("events.legion_state_events holds %d rows for LG before the state message, %d before the message of one content and a new seq, %d before the second sends, %d after them", sends[0].stateRows, seq10[0].stateRows, sends[1].stateRows, after)
	if sends[0].stateRows != 0 || seq10[0].stateRows != 3 || sends[1].stateRows != 4 || seq10[1].stateRows != 4 || after != 4 {
		t.Errorf("events.legion_state_events held %d, %d, %d and %d rows for LG before the four sends and %d after them, want 0, 3, 4, 4 and 4: three events, then one of the same content and a new seq, which no second send adds to", sends[0].stateRows, seq10[0].stateRows, sends[1].stateRows, seq10[1].stateRows, after)
	}
}

func (l *listenerSender) requireGitHubRedelivery(t *testing.T) {
	t.Helper()
	sends := l.sendsOf(filepath.Join("github-delivery", "01-default-branch-run.json"))
	if len(sends) != 2 {
		t.Fatalf("github-delivery's delivery went through the listener %d times, want twice", len(sends))
	}
	first, redelivery := sends[0], sends[1]
	t.Logf("github-delivery: the delivery stored %d (duplicate %t); GitHub's redelivery stored %d (duplicate %t), the stream holding event ids %v", first.stored, first.duplicate, redelivery.stored, redelivery.duplicate, eventIDs(redelivery.envelopes))
	if first.duplicate || first.stored != len(first.envelopes) || first.stored == 0 {
		t.Errorf("github-delivery: the delivery's first send answered duplicate %t and stored %d of %d topics, want each stored", first.duplicate, first.stored, len(first.envelopes))
	}
	if !redelivery.duplicate || redelivery.stored != 0 {
		t.Errorf("github-delivery: GitHub's redelivery answered duplicate %t and stored %d, want a duplicate on every topic and nothing stored: its key github.<GUID> names the delivery", redelivery.duplicate, redelivery.stored)
	}
	if !slices.Equal(eventIDs(first.envelopes), eventIDs(redelivery.envelopes)) {
		t.Errorf("github-delivery: the stream holds event ids %v after the redelivery, want the first send's %v", eventIDs(redelivery.envelopes), eventIDs(first.envelopes))
	}
}

func requireCIStreamAsFound(t *testing.T, listener *listenerservertest.Server) {
	t.Helper()
	on := ciLaneSetting + "=on: each workflow_job and workflow_run delivery is stored on " + topology.CIEventsStream
	testwait.Eventually(t, "the listener to log that its CI lane stores each workflow_job and workflow_run delivery on "+topology.CIEventsStream+" ("+ciLaneSetting+" on)", func() bool {
		return strings.Contains(listener.Output(), on)
	})
	var differences []string
	for line := range strings.SplitSeq(listener.Output(), "\n") {
		if strings.Contains(line, "the listener uses it as the hub holds it") {
			var record struct {
				Msg string `json:"msg"`
			}
			if json.Unmarshal([]byte(line), &record) != nil || record.Msg == "" {
				record.Msg = strings.TrimSpace(line)
			}
			differences = append(differences, record.Msg)
		}
	}
	t.Logf("the listener logged %q; the ways the CI stream it found differs from its topology row: %q", on, differences)
	if len(differences) == 0 {
		t.Errorf("the listener logged no way the CI stream differs from its row, though the store's single server holds one copy of the row's three: its check of the stream was not read")
	}
	for _, line := range differences {
		if !strings.Contains(line, "stream "+topology.CIEventsStream+": num_replicas is") {
			t.Errorf("the CI stream the store made differs from the topology row in more than its copies: %s", line)
		}
	}
}

func (l *listenerSender) requireCILane(t testing.TB) {
	t.Helper()
	window := ciLaneDuplicateWindow(t)
	const edge = 5 * time.Second
	loaded, err := telemetrytest.LoadCase(filepath.Join(eventStoreCases, "ci-job"))
	if err != nil {
		t.Fatal(err)
	}
	for _, publish := range loaded.Publishes {
		path := filepath.Join("ci-job", filepath.Base(publish.Path))
		sends := l.sendsOf(path)
		if len(sends) != 2 {
			t.Errorf("%s: the delivery went through the listener's CI lane %d times, want twice", path, len(sends))
			continue
		}
		first, again := sends[0], sends[1]
		wantFirst := "stored"
		if publish.Marker != "" {
			wantFirst = "marker"
		}
		if first.ciResult != wantFirst || first.stored != 1 || len(first.msgIDs) != 1 || first.msgIDs[0] != publish.Delivery {
			t.Errorf("%s: the first send was %s, stored %d, under message ids %v; want %s, 1, under the delivery's GUID %s", path, first.ciResult, first.stored, first.msgIDs, wantFirst, publish.Delivery)
			continue
		}
		elapsed := again.at.Sub(first.at)
		t.Logf("%s: the first send was %s on %s under message id %s; GitHub's redelivery %s later, against the stream's %s duplicate window, was %s and stored %d, the stream holding event id %v", path, first.ciResult, topology.CIEventsStream, first.msgIDs[0], elapsed.Round(time.Millisecond), window, again.ciResult, again.stored, eventIDs(again.envelopes))
		switch {
		case elapsed < window-edge:
			if again.ciResult != "duplicate" || again.stored != 0 || !slices.Equal(eventIDs(again.envelopes), eventIDs(first.envelopes)) {
				t.Errorf("%s: GitHub's redelivery %s after the first send, within the %s window, was %s and stored %d, the stream holding %v; want a duplicate storing nothing and the first send's %v", path, elapsed, window, again.ciResult, again.stored, eventIDs(again.envelopes), eventIDs(first.envelopes))
			}
		case elapsed > window+edge:
			if again.ciResult == "duplicate" || again.stored != 1 {
				t.Errorf("%s: GitHub's redelivery %s after the first send, past the %s window, was %s and stored %d; want it stored anew", path, elapsed, window, again.ciResult, again.stored)
			}
		default:
			t.Logf("%s: GitHub's redelivery came within %s of the window's end, so the stream may answer it either way", path, edge)
		}
	}
}

func ciLaneDuplicateWindow(t testing.TB) time.Duration {
	t.Helper()
	var window time.Duration
	for _, store := range topology.Declared() {
		if store.Name() == topology.CIEventsStream {
			window = store.Config().Duplicates
		}
	}
	if window == 0 {
		t.Fatalf("the topology table declares no duplicate window of %s", topology.CIEventsStream)
	}
	return window
}

type recordingTB struct {
	testing.TB
	errors []string
}

func (r *recordingTB) Errorf(format string, args ...any) {
	r.errors = append(r.errors, fmt.Sprintf(format, args...))
}

func TestTheCILaneCheckHoldsARedeliveryPastTheWindowToBeStoredAnew(t *testing.T) {
	t.Parallel()
	window := ciLaneDuplicateWindow(t)
	loaded, err := telemetrytest.LoadCase(filepath.Join(eventStoreCases, "ci-job"))
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for _, test := range []struct {
		name       string
		after      time.Duration
		redelivery string
		failure    string
	}{
		{name: "past the window, stored anew", after: window + time.Minute, redelivery: "stored"},
		{name: "past the window, a duplicate", after: window + time.Minute, redelivery: "duplicate", failure: "past the " + window.String() + " window"},
		{name: "control: within the window, a duplicate", after: time.Second, redelivery: "duplicate"},
		{name: "control: within the window, stored anew", after: time.Second, redelivery: "stored", failure: "within the " + window.String() + " window"},
	} {
		t.Run(test.name, func(t *testing.T) {
			route := &listenerSender{}
			for _, publish := range loaded.Publishes {
				path := filepath.Join("ci-job", filepath.Base(publish.Path))
				first := routedSend{path: path, at: now.Add(-test.after), ciResult: "stored", stored: 1, envelopes: []contracts.Envelope{{EventID: "first"}}, msgIDs: []string{publish.Delivery}}
				if publish.Marker != "" {
					first.ciResult = "marker"
				}
				again := routedSend{path: path, at: now, ciResult: test.redelivery, envelopes: first.envelopes, msgIDs: first.msgIDs}
				if test.redelivery == "stored" {
					again.stored, again.envelopes = 1, []contracts.Envelope{{EventID: "again"}}
				}
				route.sends = append(route.sends, first, again)
			}
			recorder := &recordingTB{TB: t}
			route.requireCILane(recorder)
			want := 0
			if test.failure != "" {
				want = len(loaded.Publishes)
			}
			if len(recorder.errors) != want {
				t.Fatalf("requireCILane failed the check %d times, want %d (once for each of ci-job's %d deliveries when it fails): %q", len(recorder.errors), want, len(loaded.Publishes), recorder.errors)
			}
			for _, failure := range recorder.errors {
				if !strings.Contains(failure, test.failure) {
					t.Errorf("requireCILane failed the check with %q, want a failure naming %q", failure, test.failure)
				}
			}
		})
	}
}

func (l *listenerSender) requireIdempotencyControl(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	loaded, err := telemetrytest.LoadCase(filepath.Join(eventStoreCases, "daemon-state"))
	if err != nil {
		t.Fatal(err)
	}
	publish := loaded.Publishes[0]
	key := rand.Text()
	body := publishRequest(t, publish, key)
	subjects := []string{publish.Topic}
	var answered []listenerwire.PublishResponse
	var stored []uint64
	for range 2 {
		before := streamCountOn(t, store.JS, subjects)
		status, answer := l.postPublish(t, body)
		if status != http.StatusOK {
			t.Fatalf("control: the state message under an idempotency_key answered %d %s, want 200", status, answer)
		}
		var accepted listenerwire.PublishResponse
		if err := json.Unmarshal([]byte(answer), &accepted); err != nil {
			t.Fatalf("control: the state message under an idempotency_key answered %s: %v", answer, err)
		}
		answered = append(answered, accepted)
		stored = append(stored, streamCountOn(t, store.JS, subjects)[publish.Topic]-before[publish.Topic])
	}
	t.Logf("control: the state message under one idempotency_key: the first send answered duplicate %t and stored %d (event id %s), the second duplicate %t and stored %d (event id %s)",
		answered[0].Duplicate, stored[0], answered[0].EventID, answered[1].Duplicate, stored[1], answered[1].EventID)
	var minted []string
	for _, message := range streamMessages(t, store.JS, consumernames.NotificationStream) {
		var envelope contracts.Envelope
		if json.Unmarshal(message.Data, &envelope) == nil && message.Subject == publish.Topic && envelope.DedupeKey == envoybustest.PublishDedupePrefix+key {
			minted = append(minted, envelope.EventID)
		}
	}
	t.Logf("control: the stream holds %d messages under %s%s: %v", len(minted), envoybustest.PublishDedupePrefix, key, minted)
	if answered[0].Duplicate || stored[0] != 1 || !answered[1].Duplicate || stored[1] != 0 || len(minted) != 1 {
		t.Errorf("control: under one idempotency_key the sends answered duplicate %t then %t and stored %d then %d, and the stream holds %d messages under %s%s; want false then true, 1 then 0, and one: the route mints publish.<key>, which the stream holds for its duplicate window",
			answered[0].Duplicate, answered[1].Duplicate, stored[0], stored[1], len(minted), envoybustest.PublishDedupePrefix, key)
	}
	store.Settle(t)
	loaded.Check(t, store)
}

func (l *listenerSender) requireUncapturedRefused(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	topic := "notifications.uncaptured." + rand.Text()
	publish := telemetrytest.Publish{Route: "listener-publish", Topic: topic, Message: "a message no stream subject captures", DedupeKey: "event-store-uncaptured", Payload: json.RawMessage(`{}`), Path: "uncaptured"}
	status, answer := l.postPublish(t, publishRequest(t, publish, ""))
	t.Logf("POST /v1/messages/publish to %s answered %d %s", topic, status, strings.TrimSpace(answer))
	if status != http.StatusBadRequest || !strings.Contains(answer, "no stream subject captures") {
		t.Errorf("POST /v1/messages/publish to %s answered %d %s, want 400 naming that no stream subject captures it", topic, status, answer)
	}
	if held := streamCountOn(t, store.JS, []string{topic})[topic]; held != 0 {
		t.Errorf("the stream holds %d messages on %s, which no stream subject captures", held, topic)
	}
}

func eventIDs(envelopes []contracts.Envelope) []string {
	ids := make([]string, 0, len(envelopes))
	for _, envelope := range envelopes {
		ids = append(ids, envelope.EventID)
	}
	return ids
}

func storeCount(t testing.TB, store *telemetrytest.Store, query string) int {
	t.Helper()
	answer := store.Query(t, telemetrytest.Admin, query)
	n, err := strconv.Atoi(answer)
	if err != nil {
		t.Fatalf("%s answered %q, not a count", query, answer)
	}
	return n
}

func clickHouseString(text string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(text) + "'"
}

func streamMessages(t testing.TB, js natsgo.JetStreamContext, stream string) []*natsgo.RawStreamMsg {
	t.Helper()
	info, err := js.StreamInfo(stream, testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	var held []*natsgo.RawStreamMsg
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := js.GetMsg(stream, seq, testnats.MaxWait(t))
		if errors.Is(err, natsgo.ErrMsgNotFound) {
			continue
		}
		if err != nil {
			t.Fatalf("read message %d of %s: %v", seq, stream, err)
		}
		held = append(held, msg)
	}
	return held
}
