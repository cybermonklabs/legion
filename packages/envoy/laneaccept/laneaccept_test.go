package laneaccept_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/laneaccept"
	"github.com/sjawhar/envoy/listenerwire"
)

// githubDelivery is a pull request delivery as the webhook listener builds it: its dedupe key
// names GitHub's delivery, so its message id is that key and its topic.
func githubDelivery() listenerwire.Envelope {
	return listenerwire.Envelope{
		EventID: "0123456789abcdef0123456789abcdef", Source: "github", SourceEventID: "6fa459ea-ee8a-4ca4-894e-db77e160355e",
		Topic: "notifications.github.octo-org.octo-repo.pr.1.opened", DedupeKey: "github.6fa459ea-ee8a-4ca4-894e-db77e160355e",
		IssuedAt: 1, PayloadSummary: "pr opened", Payload: `{"kind":"pr","action":"opened"}`, TraceID: "trace-1",
	}
}

// dispatchEvent is an issue event as Dispatch's outbox publishes it.
func dispatchEvent() listenerwire.Envelope {
	return listenerwire.Envelope{
		EventID: "dispatch-41", Source: "dispatch", SourceEventID: "41",
		Topic: "notifications.dispatch.issue.OCTO.OCTO-7.comment.created", DedupeKey: "dispatch-41",
		IssuedAt: 1, PayloadSummary: "comment", Payload: `{"id":41}`, TraceID: "trace-41",
	}
}

// legionState is a Legion daemon's state as it publishes it through the listener's publish route:
// a key its caller chose, so its message id is its event id and its topic.
func legionState() listenerwire.Envelope {
	return listenerwire.Envelope{
		EventID: "fedcba9876543210fedcba9876543210", Source: "legion", SourceEventID: "state-3",
		Topic: "notifications.legion.octo.state", DedupeKey: "legion-state-3",
		IssuedAt: 1, PayloadSummary: "state", Payload: `{"seq":3}`, TraceID: "trace-3",
	}
}

func encoded(t *testing.T, item listenerwire.Envelope) []byte {
	t.Helper()
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func withMsgID(id string) natsgo.Header {
	return natsgo.Header{natsgo.MsgIdHdr: []string{id}}
}

func TestMsgIDNamesTheEventByItsKeyWhenTheKeyNamesItElseByItsEventID(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		item listenerwire.Envelope
		want string
	}{
		{"a GitHub delivery", githubDelivery(), "github.6fa459ea-ee8a-4ca4-894e-db77e160355e:notifications.github.octo-org.octo-repo.pr.1.opened"},
		{"a Dispatch event", dispatchEvent(), "dispatch-41:notifications.dispatch.issue.OCTO.OCTO-7.comment.created"},
		{"a Legion daemon state", legionState(), "fedcba9876543210fedcba9876543210:notifications.legion.octo.state"},
		{"an envelope with a key its caller chose and no event id", func() listenerwire.Envelope {
			item := legionState()
			item.EventID = " "
			return item
		}(), ""},
	} {
		if got := laneaccept.MsgID(row.item); got != row.want {
			t.Errorf("%s: MsgID = %q, want %q", row.name, got, row.want)
		}
	}
}

// The message id is the one the bus names a forward by too: a key and the subject it is stored on.
func TestMsgIDIsTheBussForwardIDOfTheKeyAndTopic(t *testing.T) {
	t.Parallel()
	item := githubDelivery()
	if got, want := laneaccept.MsgID(item), bus.ForwardMsgID(item.DedupeKey, item.Topic); got != want {
		t.Fatalf("MsgID = %q, want bus.ForwardMsgID's %q", got, want)
	}
}

func TestNotificationAcceptsAGenuinePublishAndItsRepublish(t *testing.T) {
	t.Parallel()
	for _, item := range []listenerwire.Envelope{githubDelivery(), dispatchEvent(), legionState()} {
		data := encoded(t, item)
		for _, id := range []string{laneaccept.MsgID(item), laneaccept.RepublishMsgID(laneaccept.MsgID(item), 17)} {
			got, reason := laneaccept.Notification(item.Topic, withMsgID(id), data)
			if reason != laneaccept.OK {
				t.Errorf("%s under %q: reason %q, want ok", item.Topic, id, reason)
			}
			if got.EventID != item.EventID || got.Payload != item.Payload {
				t.Errorf("%s under %q: returned envelope %+v, want the stored one", item.Topic, id, got)
			}
		}
	}
}

// A republish message id, <id>.republish.<seq> with seq a positive decimal integer and nothing after
// it, names its id, and nothing else does: no seq, seq 0, a leading zero, a sign, trailing text or an
// empty id. The table is Dispatch's CI intake's for the same grammar.
func TestARepublishMessageIDNamesItsID(t *testing.T) {
	t.Parallel()
	for msgID, want := range map[string]string{
		"delivery-1.republish.7":                               "delivery-1",
		"repair:check_run:octo-org/octo-repo:5:9.republish.12": "repair:check_run:octo-org/octo-repo:5:9",
		"a.b.republish.3":                                      "a.b",
		"delivery-1.republish.7.republish.8":                   "delivery-1.republish.7",
		laneaccept.RepublishMsgID("github.d:notifications.github.o.r.push", 18446744073709551615): "github.d:notifications.github.o.r.push",
	} {
		if got, ok := laneaccept.RepublishOf(msgID); !ok || got != want {
			t.Errorf("RepublishOf(%q) = %q, %t, want %q, true", msgID, got, ok, want)
		}
	}
	for _, msgID := range []string{
		"delivery-1", "delivery-1.republish.", "delivery-1.republish.0", "delivery-1.republish.07",
		"delivery-1.republish.+7", "delivery-1.republish.-7", "delivery-1.republish.7x", "delivery-1.republish.7.",
		".republish.7", "delivery-1.republished.7", "",
	} {
		if got, ok := laneaccept.RepublishOf(msgID); ok {
			t.Errorf("RepublishOf(%q) = %q, true, want it refused", msgID, got)
		}
	}
}

func TestNotificationRefusesEachCopyAGenuinePublishIsNot(t *testing.T) {
	t.Parallel()
	item := githubDelivery()
	data := encoded(t, item)
	genuine := laneaccept.MsgID(item)
	rows := []struct {
		name    string
		subject string
		header  natsgo.Header
		data    []byte
		want    laneaccept.Reason
	}{
		{"no header at all (a no_hdr direct get)", item.Topic, nil, data, laneaccept.MsgIDMismatch},
		{"another message id", item.Topic, withMsgID("github.other:" + item.Topic), data, laneaccept.MsgIDMismatch},
		{"the id of another topic", item.Topic, withMsgID(item.DedupeKey + ":notifications.github.octo-org.octo-repo.push"), data, laneaccept.MsgIDMismatch},
		{"a republish id with no sequence", item.Topic, withMsgID(genuine + ".republish."), data, laneaccept.MsgIDMismatch},
		{"a republish id with a sequence that is no number", item.Topic, withMsgID(genuine + ".republish.1a"), data, laneaccept.MsgIDMismatch},
		{"a republish id with a sign", item.Topic, withMsgID(genuine + ".republish.+1"), data, laneaccept.MsgIDMismatch},
		{"a republish id with a leading zero", item.Topic, withMsgID(genuine + ".republish.017"), data, laneaccept.MsgIDMismatch},
		{"a republish of a republish", item.Topic, withMsgID(laneaccept.RepublishMsgID(laneaccept.RepublishMsgID(genuine, 3), 4)), data, laneaccept.MsgIDMismatch},
		{"stored under another subject", "notifications.agent.ses_a", withMsgID(genuine), data, laneaccept.Subject},
		{"a body that is no JSON", item.Topic, withMsgID(genuine), []byte("not json"), laneaccept.NotAnEnvelope},
		{"a JSON body with no topic", item.Topic, withMsgID(genuine), []byte(`{"type":"io.nats.jetstream.api.v1.stream_msg_get_response"}`), laneaccept.NotAnEnvelope},
		{"a JSON null", item.Topic, withMsgID(genuine), []byte("null"), laneaccept.NotAnEnvelope},
	}
	for _, header := range []string{"Nats-Stream", "Nats-Sequence", "Nats-Subject", "Nats-Time-Stamp"} {
		h := withMsgID(genuine)
		h.Set(header, "x")
		rows = append(rows, struct {
			name    string
			subject string
			header  natsgo.Header
			data    []byte
			want    laneaccept.Reason
		}{"a direct get's " + header + " header", item.Topic, h, data, laneaccept.DirectGetHeader})
	}
	for _, row := range rows {
		if _, reason := laneaccept.Notification(row.subject, row.header, row.data); reason != row.want {
			t.Errorf("%s: reason %q, want %q", row.name, reason, row.want)
		}
	}
}

func TestCIAcceptsTheSourceEventIDAndItsRepublishAndRefusesTheRest(t *testing.T) {
	t.Parallel()
	const subject = contracts.CITopicPrefix + "octo-org.octo-repo.workflow_job"
	item := listenerwire.Envelope{
		EventID: "0123456789abcdef0123456789abcdef", Source: "github", SourceEventID: "6fa459ea-ee8a-4ca4-894e-db77e160355e",
		Topic: subject, DedupeKey: "github.6fa459ea-ee8a-4ca4-894e-db77e160355e", IssuedAt: 1, PayloadSummary: "job", Payload: "{}",
	}
	data := encoded(t, item)
	for _, id := range []string{item.SourceEventID, laneaccept.RepublishMsgID(item.SourceEventID, 3)} {
		if _, reason := laneaccept.CI(subject, withMsgID(id), data); reason != laneaccept.OK {
			t.Errorf("under %q: reason %q, want ok", id, reason)
		}
	}
	noSource := item
	noSource.SourceEventID = ""
	directGet := withMsgID(item.SourceEventID)
	directGet.Set("Nats-Sequence", "9")
	for _, row := range []struct {
		name    string
		subject string
		header  natsgo.Header
		data    []byte
		want    laneaccept.Reason
	}{
		{"a no_hdr direct get", subject, nil, data, laneaccept.MsgIDMismatch},
		{"the notification lane's id", subject, withMsgID(laneaccept.MsgID(item)), data, laneaccept.MsgIDMismatch},
		{"a direct get with its headers", subject, directGet, data, laneaccept.DirectGetHeader},
		{"stored off the CI lane", "notifications.github.octo-org.octo-repo.workflow_job", withMsgID(item.SourceEventID), data, laneaccept.Subject},
		{"an envelope with no source event id", subject, withMsgID(""), encoded(t, noSource), laneaccept.NotAnEnvelope},
		{"a body that is no envelope", subject, withMsgID(item.SourceEventID), []byte("{}"), laneaccept.NotAnEnvelope},
	} {
		if _, reason := laneaccept.CI(row.subject, row.header, row.data); reason != row.want {
			t.Errorf("%s: reason %q, want %q", row.name, reason, row.want)
		}
	}
}

func TestCoversDispatchsGitHubsAndTheLegionStateLanesAlone(t *testing.T) {
	t.Parallel()
	for subject, want := range map[string]bool{
		bus.DispatchTopicPrefix + "issue.OCTO.OCTO-7.comment.created": true,
		contracts.GithubTopicPrefix + "octo-org.octo-repo.pr.1.opened":  true,
		contracts.LegionStateSubject("octo"):                            true,
		"notifications.legion.wake":                                     false,
		"notifications.legion.OCTO.OCTO-5":                              false,
		"notifications.legion.octo.x.state":                             false,
		contracts.AgentTopicPrefix + "ses_a":                            false,
		"notifications.slack.channel.c-1":                               false,
		contracts.CITopicPrefix + "octo-org.octo-repo.workflow_job":     false,
		bus.ExceptionTopicPrefix + bus.DispatchTopicPrefix + "issue.x":  false,
	} {
		if got := laneaccept.Covers(subject); got != want {
			t.Errorf("Covers(%q) = %v, want %v", subject, got, want)
		}
	}
}

// dedupeKeyNamesItsEvent's test in packages/contracts/src/envelope.test.ts reads the same rows: the
// stream's MsgId and every host's dedupe answer one question, so a key either side misjudges is a
// repeat one of them drops and the other does not, or a distinct event both lose.
func TestDedupeKeyNamesTheUpstreamEvent(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("..", "..", "contracts", "fixtures", "dedupe-keys.json"))
	if err != nil {
		t.Fatalf("read the dedupe-key fixture: %v", err)
	}
	var fixture struct {
		Keys []struct {
			Name     string                `json:"name"`
			Envelope listenerwire.Envelope `json:"envelope"`
			Names    bool                  `json:"names"`
		} `json:"keys"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the dedupe-key fixture: %v", err)
	}
	if len(fixture.Keys) == 0 {
		t.Fatal("the dedupe-key fixture holds no rows")
	}
	for _, row := range fixture.Keys {
		if got := laneaccept.DedupeKeyNamesTheUpstreamEvent(row.Envelope); got != row.Names {
			t.Errorf("%s: DedupeKeyNamesTheUpstreamEvent = %v, want %v", row.Name, got, row.Names)
		}
	}
}

// The copy Dispatch queues itself for a session no store of the listener's holds and the send the
// listener's route stores are one message to the stream only while the stream counts their one key
// as naming the event, and a send that names no key is given a minted key the stream counts too.
func TestAnAgentSendsKeyNamesItsEvent(t *testing.T) {
	t.Parallel()
	for _, item := range []listenerwire.Envelope{
		contracts.AgentSendEnvelope("ses_a", "msg-1:send", contracts.Message{Source: "dispatch", Text: "look"}),
		contracts.AgentSendEnvelope("ses_a", "", contracts.Message{Text: "hi"}),
	} {
		if !laneaccept.DedupeKeyNamesTheUpstreamEvent(item) {
			t.Errorf("the stream would not take dedupe key %q from %q as naming its event, so it would store both copies", item.DedupeKey, item.Source)
		}
		if !strings.HasPrefix(laneaccept.MsgID(item), item.DedupeKey+":") {
			t.Errorf("MsgID = %q, want the key %q and the topic", laneaccept.MsgID(item), item.DedupeKey)
		}
	}
}

// The cases ClickHouse's reader of these lanes, which applies the same rule in its own language, is
// tested against too: this file is the notification_reader_cases key of the CI lane's examples file
// as `jq '.notification_reader_cases'` prints it, so the two readers decide each case alike. Each
// case is a stored message (its subject, its headers and its envelope's encoding) and the reason
// the rule gives.
func TestNotificationDecidesEachSharedCaseAsTheOtherReadersDo(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join("testdata", "notification_reader_cases.json"))
	if err != nil {
		t.Fatalf("read the shared cases: %v", err)
	}
	var shared struct {
		Cases []struct {
			Name     string            `json:"name"`
			Subject  string            `json:"subject"`
			Headers  map[string]string `json:"headers"`
			Envelope json.RawMessage   `json:"envelope"`
			Reason   laneaccept.Reason `json:"reason"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(raw, &shared); err != nil {
		t.Fatalf("decode the shared cases: %v", err)
	}
	if len(shared.Cases) == 0 {
		t.Fatal("UNKNOWN: the shared cases file holds no case")
	}
	for _, c := range shared.Cases {
		header := natsgo.Header{}
		for name, value := range c.Headers {
			header.Set(name, value)
		}
		if _, reason := laneaccept.Notification(c.Subject, header, c.Envelope); reason != c.Reason {
			t.Errorf("%s: reason %q, want %q", c.Name, reason, c.Reason)
		}
	}
}
