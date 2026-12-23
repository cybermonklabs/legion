package outbox

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf16"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// What one event carries of an item is bounded in UTF-16 units and sent in bytes, so every
// bound here is proved against the server's own maximum payload rather than counted on paper.
// These tests run a real NATS server.

// widestText is text of exactly units UTF-16 units at its worst case in bytes: a character
// outside ASCII but inside the Basic Multilingual Plane is one unit and three bytes, so a bound
// in units buys three times as many bytes as units, more than any other shape of text can. The
// markers at its ends make a truncation at either end visible in a failure.
func widestText(t *testing.T, units int) string {
	t.Helper()
	// ASCII, so each marker's bytes are its UTF-16 units.
	const head, tail = "HEAD:", ":TAIL"
	text := head + strings.Repeat("あ", units-len(head)-len(tail)) + tail
	if got := len(utf16.Encode([]rune(text))); got != units {
		t.Fatalf("the text is %d UTF-16 units, want %d", got, units)
	}
	return text
}

// capBody is the longest body an event carries whole, at its worst case in bytes.
func capBody(t *testing.T) string {
	t.Helper()
	return widestText(t, contracts.DispatchEventBodyMax)
}

// eventPayload is the payload of the one event that arrived on topic, decoded out of its
// envelope. It fails the test when nothing arrives before the test binary's deadline.
func eventPayload(t *testing.T, received <-chan *natsgo.Msg, topic string) (contracts.Envelope, map[string]any) {
	t.Helper()
	message := testwait.Receive(t, "an event on "+topic, received)
	var envelope contracts.Envelope
	if err := json.Unmarshal(message.Data, &envelope); err != nil {
		t.Fatalf("decode the envelope on %s: %v", topic, err)
	}
	var delivered struct {
		Payload map[string]any `json:"payload"`
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &delivered); err != nil {
		t.Fatalf("decode the event the envelope on %s carries: %v", topic, err)
	}
	return envelope, delivered.Payload
}

// A comment body of exactly the share an event carries reaches a subscriber through a real NATS
// server, byte for byte. Dispatch stores a body the API accepted whether or not the bus can
// carry it, and the outbox marks an event published once NATS took its envelope: a body too
// large for the server's maximum payload would be recorded as delivered and reach no agent
// session at all, silently. The share is counted in UTF-16 units and the payload in bytes, so
// this holds the widest body the share allows (capBody) against the server's 1 MiB default.
func TestRunDeliversACommentBodyAtTheEventShareThroughNATS(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	client, subscriber, _ := grantedNATS(t, "notifications.dispatch.>", "_INBOX.>", "$JS.API.>")
	issueTopic := "notifications.dispatch.issue.T-1.comment.created"
	received := subscribe(t, subscriber, issueTopic)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	body := capBody(t)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: body,
		}},
	})
	stop := run(t, database, client, broker)
	defer stop()

	waitFor(t, "the event marked published", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	_, payload := eventPayload(t, received, issueTopic)
	t.Logf("a body of %d UTF-16 units arrived against a maximum payload of %d",
		contracts.DispatchEventBodyMax, subscriber.MaxPayload())
	if payload["body"] != body {
		t.Fatalf("the delivered body is %d bytes, want the %d bytes published unchanged",
			len(payload["body"].(string)), len(body))
	}
	if _, cut := payload["body_truncated"]; cut {
		t.Fatalf("a body at the event share says it was cut: %v", payload["body_truncated"])
	}
}

// The largest event Dispatch publishes is an ask.answered: it carries the ask's whole wording,
// the labels the human chose and the answer's text at once, each bounded in UTF-16 units
// (asks.go's validateAskWording, ask_transitions.go's text). At their worst case in bytes they
// still reach a subscriber whole.
func TestRunDeliversTheWidestAnsweredAskThroughNATS(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	client, subscriber, _ := grantedNATS(t, "notifications.dispatch.>", "_INBOX.>", "$JS.API.>")
	issueTopic := "notifications.dispatch.issue.T-1.ask.answered"
	received := subscribe(t, subscriber, issueTopic)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	// The question and the option labels share one bound, and the answer's text has its own.
	label := widestText(t, 1_000)
	question := widestText(t, contracts.DispatchEventBodyMax-1_000)
	answer := capBody(t)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "ask.answered", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Ask{
			ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"),
			Question: question, State: "answered",
			Options: []model.AskOption{{Label: label}},
			Answer:  &model.AskAnswer{User: "alice", Selected: []string{label}, Text: &answer},
		},
	})
	stop := run(t, database, client, broker)
	defer stop()

	waitFor(t, "the event marked published", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	_, payload := eventPayload(t, received, issueTopic)
	t.Logf("an answered ask of %d question units, a %d-unit label and a %d-unit answer arrived against a maximum payload of %d",
		contracts.DispatchEventBodyMax-1_000, 1_000, contracts.DispatchEventBodyMax, subscriber.MaxPayload())
	if payload["question"] != question {
		t.Fatalf("the delivered question is %d bytes, want the %d bytes published unchanged",
			len(payload["question"].(string)), len(question))
	}
	delivered, _ := payload["answer"].(map[string]any)
	if delivered["text"] != answer {
		t.Fatalf("the delivered answer text is not the %d bytes published", len(answer))
	}
	if chosen, _ := delivered["selected"].([]any); len(chosen) != 1 || chosen[0] != label {
		t.Fatalf("the delivered answer chose %v, want the one %d-byte label published", chosen, len(label))
	}
}

func TestRunDropsDirectCopiesToInvalidStoredSessions(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	askID := seedAsk(t, database, "T-1", model.Actor{Kind: "session", ID: "AUTHOR.victim"}, "Ship it?")
	for _, invalid := range []string{"TT.victim", "a*sterisk", "an>gle", "has space"} {
		seedFollower(t, database, askID, invalid)
	}
	// Use SQL to model an older row without applying the follower writer's text cleanup.
	if _, err := database.Pool.Exec(t.Context(), `
		insert into ask_followers (ask_id, session_id) values ($1, 'has' || chr(1) || 'control')
	`, askID); err != nil {
		t.Fatal(err)
	}
	seedFollower(t, database, askID, "session-follower")
	seedFollower(t, database, askID, "run-holds/example")
	claimIssue(t, database, "T-1", model.Actor{Kind: "session", ID: "OTHER.victim"})
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "ask.answered", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.Ask{ID: askID, IssueKey: new("T-1"), Question: "Ship it?", State: "answered"},
	})
	const issueTopic = "notifications.dispatch.issue.T-1.ask.answered"
	const followerTopic = "notifications.agent.session-follower"
	const slashTopic = "notifications.agent.run-holds/example"
	client, subscriber, _ := grantedNATS(t, "notifications.>", "_INBOX.>", "$JS.API.>")
	issue := subscribe(t, subscriber, issueTopic)
	follower := subscribe(t, subscriber, followerTopic)
	slashFollower := subscribe(t, subscriber, slashTopic)
	victim := subscribe(t, subscriber, "notifications.agent.*.victim")
	var logged lockedBuffer
	stop := runDeps(t, Deps{
		Store: database, Publisher: client, Broker: broker, Listen: database.Pool.Listener,
		Logger: slog.New(slog.NewTextHandler(&logged, nil)),
	})
	defer stop()

	for _, envelope := range []contracts.Envelope{
		readSessionAnswer(t, issue, issueTopic, askID),
		readSessionAnswer(t, follower, followerTopic, askID),
	} {
		if envelope.SourceEventID != fmt.Sprint(event.ID) {
			t.Fatalf("answer on %s came from event %s, want %d", envelope.Topic, envelope.SourceEventID, event.ID)
		}
	}
	waitFor(t, "the answer to settle", func() bool { return publishedAt(t, database, event.ID) != nil })
	flushSubscriber(t, subscriber)
	select {
	case msg := <-victim:
		t.Errorf("session victim received the answer on %s", msg.Subject)
	default:
	}
	select {
	case msg := <-slashFollower:
		var envelope contracts.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			t.Fatal(err)
		}
		if envelope.Topic != slashTopic || envelope.SourceEventID != fmt.Sprint(event.ID) {
			t.Errorf("slash-ID follower got %s for event %s, want %s for %d", envelope.Topic, envelope.SourceEventID, slashTopic, event.ID)
		}
	default:
		t.Errorf("slash-ID follower got no answer on %s", slashTopic)
	}
	got, attempts := publishedDestinations(t, database, event.ID)
	want := []string{issueTopic, "notifications.dispatch.issue.TT.T-1.ask.answered", followerTopic, slashTopic}
	slices.Sort(got)
	slices.Sort(want)
	if attempts != 0 || !slices.Equal(got, want) {
		t.Errorf("answer settled with destinations %v and %d attempts, want %v and no failed attempts", got, attempts, want)
	}
	var refusals map[string]string
	if err := database.Pool.QueryRow(t.Context(), `select refused_destinations from events where id = $1`, event.ID).Scan(&refusals); err != nil {
		t.Fatal(err)
	}
	if len(refusals) != 7 {
		t.Errorf("recorded %d invalid destinations, want seven: %v", len(refusals), refusals)
	}
	for _, subject := range []string{
		"notifications.agent.AUTHOR.victim", "notifications.agent.OTHER.victim", "notifications.agent.TT.victim",
		"notifications.agent.a*sterisk", "notifications.agent.an>gle", "notifications.agent.has space", "notifications.agent.has\x01control",
	} {
		if got := refusals[subject]; got != "session ID is not one literal NATS subject token" {
			t.Errorf("refusal for %q = %q, want a token validation refusal", subject, got)
		}
	}
	stop()
	wantLog := fmt.Sprintf(`msg="dispatch outbox: invalid direct session destination" event_id=%d`, event.ID)
	if count := strings.Count(logged.String(), wantLog); count != 1 {
		t.Errorf("logged %d refusals for one answer, want one", count)
	}
}

func readSessionAnswer(t *testing.T, received <-chan *natsgo.Msg, topic, askID string) contracts.Envelope {
	t.Helper()
	envelope, payload := eventPayload(t, received, topic)
	if envelope.Topic != topic || payload["id"] != askID {
		t.Fatalf("answer on %s was for ask %v with envelope topic %s, want %s on %s", topic, payload["id"], envelope.Topic, askID, topic)
	}
	return envelope
}

// An event NATS refuses - here a comment whose body is 1,200,000 characters, past the server's
// maximum payload - used to be logged, counted and marked published, so it reached nobody. Now
// a stand-in goes out in its place: the same topic, the same event id and the same
// payload_summary, with the payload's short top-level fields kept, its long one gone, and
// payload_omitted saying so. A reader then knows which comment to read.
func TestRunPublishesAStandInForAnEventNATSRefuses(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	client, subscriber, _ := grantedNATS(t, "notifications.dispatch.>", "_INBOX.>", "$JS.API.>")
	issueTopic := "notifications.dispatch.issue.T-1.comment.created"
	received := subscribe(t, subscriber, issueTopic)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	const commentID = "5a660655-04ad-4ce0-8a9b-93dd03c412b7"
	body := strings.Repeat("a", 1_200_000)
	if int64(len(body)) <= subscriber.MaxPayload() {
		t.Fatalf("a body of %d bytes fits the server's maximum payload of %d, so it is not refused",
			len(body), subscriber.MaxPayload())
	}
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{Comment: model.Comment{
			ID: commentID, IssueKey: new("T-1"), Body: body,
			Author: model.Actor{Kind: "user", ID: "alice"},
		}},
	})
	stop := run(t, database, client, broker)
	defer stop()

	waitFor(t, "the event marked published", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	envelope, payload := eventPayload(t, received, issueTopic)
	if envelope.Topic != issueTopic {
		t.Fatalf("the stand-in arrived on %s, want %s", envelope.Topic, issueTopic)
	}
	if want := "dispatch-" + strconv.FormatInt(event.ID, 10); envelope.EventID != want {
		t.Fatalf("the stand-in's event id is %q, want %q", envelope.EventID, want)
	}
	want := payloadSummary(model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Payload: map[string]any{"body": body},
	}, "")
	if envelope.PayloadSummary != want {
		t.Fatalf("the stand-in's payload_summary is %q, want the refused event's %q", envelope.PayloadSummary, want)
	}
	if payload["payload_omitted"] != true {
		t.Fatalf("the stand-in does not say its payload was left out: %v", payload)
	}
	if payload["id"] != commentID {
		t.Fatalf("the stand-in dropped the comment's id, so no reader can read the comment: %v", payload)
	}
	if _, kept := payload["body"]; kept {
		t.Fatalf("the stand-in kept the body NATS refused, so it is refused too")
	}
	if payload["issue_key"] != "T-1" {
		t.Fatalf("the stand-in dropped the issue key, a short field: %v", payload)
	}
}

// A plan.recorded past the server's maximum payload, here a plan of 25,000 tasks, goes out as
// a stand-in too, on its record subject, which is what lets a reader of the stream (a reader of
// the event store) tell that it holds the plan's event and not the plan: the payload keeps
// the plan's id, issue, generation and source, says payload_omitted, and leaves the tasks out,
// and the event keeps its id, its issue and project, and seq 0. The reader reads the whole event
// by that id from GET /api/v1/events/log, which serves every row whatever owns it: a record is a
// row no issue owns, so the issue's events list does not hold it.
func TestRunPublishesAStandInForAPlanNATSRefuses(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	client, subscriber, _ := grantedNATS(t, "notifications.dispatch.>", "_INBOX.>", "$JS.API.>")
	recordTopic := contracts.DispatchRecordSubject("TT", "T-1", "plan.recorded")
	received := subscribe(t, subscriber, recordTopic)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	const planID = "0f6b6a0e-3c8e-4f55-9d3a-6f3e7a1b2c4d"
	tasks := make([]model.PlanTask, 25_000)
	for index := range tasks {
		tasks[index] = model.PlanTask{ID: fmt.Sprintf("task-%05d", index), Steps: []string{"implement", "test", "review"}}
	}
	plan := model.PlanRecordedEventPayload{
		PlanRecord: model.PlanRecord{ID: planID, Issue: "T-1", Generation: 1, Source: "default", Tasks: tasks},
		Changed:    []string{"issue", "generation", "source", "tasks"},
	}
	if encoded, err := json.Marshal(plan); err != nil {
		t.Fatal(err)
	} else if int64(len(encoded)) <= subscriber.MaxPayload() {
		t.Fatalf("a plan of %d bytes fits the server's maximum payload of %d, so it is not refused",
			len(encoded), subscriber.MaxPayload())
	}
	event := appendEvent(t, database, broker, model.Event{
		Type: "plan.recorded", Actor: model.Actor{Kind: "session", ID: "legion-daemon:T"}, Payload: plan,
	})
	stop := run(t, database, client, broker)
	defer stop()

	waitFor(t, "the event marked published", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	envelope, payload := eventPayload(t, received, recordTopic)
	if envelope.Topic != recordTopic {
		t.Fatalf("the stand-in arrived on %s, want %s", envelope.Topic, recordTopic)
	}
	if want := "dispatch-" + strconv.FormatInt(event.ID, 10); envelope.EventID != want {
		t.Fatalf("the stand-in's event id is %q, want %q", envelope.EventID, want)
	}
	if payload["payload_omitted"] != true {
		t.Fatalf("the stand-in does not say its payload was left out: %v", payload)
	}
	if payload["id"] != planID || payload["issue"] != "T-1" || payload["source"] != "default" || payload["generation"] != float64(1) {
		t.Fatalf("the stand-in dropped a short field of the plan, so a reader cannot tell which plan it is: %v", payload)
	}
	if _, kept := payload["tasks"]; kept {
		t.Fatalf("the stand-in kept the tasks NATS refused, so it is refused too")
	}
	var stored struct {
		ID       int64   `json:"id"`
		IssueKey *string `json:"issue_key"`
		Project  string  `json:"project"`
		Seq      int64   `json:"seq"`
	}
	if err := json.Unmarshal([]byte(envelope.Payload), &stored); err != nil {
		t.Fatal(err)
	}
	if stored.ID != event.ID || stored.IssueKey == nil || *stored.IssueKey != "T-1" || stored.Project != "TT" || stored.Seq != 0 {
		t.Fatalf("the stand-in's event is %+v, want event %d of issue T-1 in project TT at seq 0", stored, event.ID)
	}
	request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/events/log?after=%d&limit=1", stored.ID-1), nil)
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	answerRoute(t, database, broker).ServeHTTP(response, request)
	var logged []struct {
		ID      int64                          `json:"id"`
		Payload model.PlanRecordedEventPayload `json:"payload"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &logged) != nil {
		t.Fatalf("read event %d from the event log: status=%d body=%.200s", stored.ID, response.Code, response.Body.String())
	}
	if len(logged) != 1 || logged[0].ID != event.ID || logged[0].Payload.ID != planID || len(logged[0].Payload.Tasks) != len(tasks) {
		t.Fatalf("the event log's read after %d holds %d events, want event %d with plan %s and its %d tasks whole",
			stored.ID-1, len(logged), event.ID, planID, len(tasks))
	}
}

// A person's reply in an ask's thread whose event NATS refuses still tells each reader whether
// the ask is its own: the stand-in keeps ask_sessions whole, here seven session ids that encode
// past the standInPayloadFieldBytes it keeps of any other field, in the order the event carried
// them. Without them each owner's card, the asker's among them, would read the reply as a comment
// on an issue, with no command that answers the ask and no turn.
func TestRunStandInKeepsAnAsksSessionsWholeThroughNATS(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	client, subscriber, _ := grantedNATS(t, "notifications.dispatch.>", "_INBOX.>", "$JS.API.>")
	issueTopic := "notifications.dispatch.issue.T-1.comment.created"
	received := subscribe(t, subscriber, issueTopic)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	const askID = "7f3c9a2e-1b4d-4e8f-9a6c-2d5e8b1f4a70"
	owners := make([]string, 7)
	for i := range owners {
		owners[i] = fmt.Sprintf("01a1e182-0be0-7786-b3f7-%012d", i+1)
	}
	if encoded, err := json.Marshal(owners); err != nil || len(encoded) <= standInPayloadFieldBytes {
		t.Fatalf("the ask's %d sessions encode to %d bytes (%v), want more than the %d a stand-in keeps of another field",
			len(owners), len(encoded), err, standInPayloadFieldBytes)
	}
	body := strings.Repeat("a", 1_200_000)
	if int64(len(body)) <= subscriber.MaxPayload() {
		t.Fatalf("a body of %d bytes fits the server's maximum payload of %d, so it is not refused",
			len(body), subscriber.MaxPayload())
	}
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "comment.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.CommentEventPayload{
			Comment: model.Comment{
				ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"), Body: body,
				Author: model.Actor{Kind: "user", ID: "alice"}, AskID: new(askID),
			},
			AskSessions: owners,
		},
	})
	stop := run(t, database, client, broker)
	defer stop()

	waitFor(t, "the event marked published", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	_, payload := eventPayload(t, received, issueTopic)
	if payload["payload_omitted"] != true {
		t.Fatalf("the copy does not say its payload was left out, so it is no stand-in: %v", payload["payload_omitted"])
	}
	if _, kept := payload["body"]; kept {
		t.Fatalf("the stand-in kept the body NATS refused, so it is refused too")
	}
	if payload["ask_id"] != askID {
		t.Fatalf("the stand-in's ask_id is %v, want %s", payload["ask_id"], askID)
	}
	listed, _ := payload["ask_sessions"].([]any)
	kept := make([]string, 0, len(listed))
	for _, session := range listed {
		id, _ := session.(string)
		kept = append(kept, id)
	}
	if !slices.Equal(kept, owners) {
		t.Fatalf("the stand-in's ask_sessions is %v, want the ask's %d sessions whole and in order: %v",
			payload["ask_sessions"], len(owners), owners)
	}
}

// A person's reply in the thread of a project document's ask names that document only in
// project_key and artifact_slug: an owner reads the reply on its own topic, which names no
// document, and its card's command that answers the ask posts into the document those two name.
// A slug grows with the document's name, here past the standInPayloadFieldBytes a stand-in keeps
// of any other field, so the stand-in NATS carries in place of the refused event keeps both whole,
// beside ask_sessions. Without them the owner's card would carry no command that answers the ask.
func TestRunStandInKeepsTheDocumentOfADocumentAsksReplyWholeThroughNATS(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	client, subscriber, _ := grantedNATS(t, "notifications.dispatch.>", "_INBOX.>", "$JS.API.>")
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	alice := model.Actor{Kind: "user", ID: "alice"}
	slug := strings.TrimSuffix(strings.Repeat("design-notes-for-the-queue-", 11), "-")
	if encoded, err := json.Marshal(slug); err != nil || len(encoded) <= standInPayloadFieldBytes {
		t.Fatalf("the slug encodes to %d bytes (%v), want more than the %d a stand-in keeps of another field",
			len(encoded), err, standInPayloadFieldBytes)
	}
	document := seedDocument(t, database, nil, slug, alice)
	documentTopic := "notifications.dispatch.document.TT." + slug + ".comment.created"
	received := subscribe(t, subscriber, documentTopic)
	const askID = "7f3c9a2e-1b4d-4e8f-9a6c-2d5e8b1f4a70"
	const owner = "01a1e182-0be0-7786-b3f7-a997f855c04b"
	body := strings.Repeat("a", 1_200_000)
	if int64(len(body)) <= subscriber.MaxPayload() {
		t.Fatalf("a body of %d bytes fits the server's maximum payload of %d, so it is not refused",
			len(body), subscriber.MaxPayload())
	}
	event := appendEvent(t, database, broker, model.Event{
		ArtifactID: new(document), Project: "TT", Type: "comment.created", Actor: alice,
		Payload: model.CommentEventPayload{
			Comment: model.Comment{
				ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", ArtifactID: new(document), Body: body,
				Author: alice, AskID: new(askID),
			},
			ProjectKey: "TT", ArtifactSlug: slug, AskSessions: []string{owner},
		},
	})
	stop := run(t, database, client, broker)
	defer stop()

	waitFor(t, "the event marked published", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	_, payload := eventPayload(t, received, documentTopic)
	if payload["payload_omitted"] != true {
		t.Fatalf("the copy does not say its payload was left out, so it is no stand-in: %v", payload["payload_omitted"])
	}
	if _, kept := payload["body"]; kept {
		t.Fatalf("the stand-in kept the body NATS refused, so it is refused too")
	}
	if payload["project_key"] != "TT" {
		t.Fatalf("the stand-in's project_key is %v, want TT", payload["project_key"])
	}
	if payload["artifact_slug"] != slug {
		t.Fatalf("the stand-in's artifact_slug is %v, want the document's %d-byte slug whole: %s",
			payload["artifact_slug"], len(slug), slug)
	}
	if listed, _ := payload["ask_sessions"].([]any); payload["ask_id"] != askID || !slices.Equal(listed, []any{owner}) {
		t.Fatalf("the stand-in names ask %v and its sessions %v, want ask %s and [%s]",
			payload["ask_id"], payload["ask_sessions"], askID, owner)
	}
}

// An answer whose text names many parties records each of them in named_targets, and the outbox
// sends the answer to each (addAnswerParties): a named session on its own topic. A named Legion
// controller's plugin reads named_targets to know the answer is addressed to it, and takes the
// answer only then. Here the answer's text is past the server's maximum payload, so NATS refuses
// the event and a stand-in goes to each named party in its place, and named_targets encodes past
// the standInPayloadFieldBytes a stand-in keeps of any other field. The stand-in a named session
// receives keeps named_targets whole and in order, with the session among them, and leaves out
// the answer. A session the answer does not name receives nothing.
func TestRunStandInKeepsAnAnswersNamedPartiesWholeThroughNATS(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	client, subscriber, _ := grantedNATS(t,
		"notifications.dispatch.>", "notifications.agent.>", "_INBOX.>", "$JS.API.>")
	const controller = "01a1e182-0be0-7786-b3f7-a997f855c04b"
	const unnamed = "01a1e182-0be0-7786-b3f7-a997f855c0ff"
	named := []string{"session:" + controller}
	for i := range 7 {
		named = append(named, fmt.Sprintf("session:01a1e182-0be0-7786-b3f7-%012d", i+1))
	}
	if encoded, err := json.Marshal(named); err != nil || len(encoded) <= standInPayloadFieldBytes {
		t.Fatalf("the answer's %d named parties encode to %d bytes (%v), want more than the %d a stand-in keeps of another field",
			len(named), len(encoded), err, standInPayloadFieldBytes)
	}
	controllerTopic := contracts.LegacyAgentSubject(controller)
	unnamedTopic := contracts.LegacyAgentSubject(unnamed)
	received := subscribe(t, subscriber, controllerTopic)
	unaddressed := subscribe(t, subscriber, unnamedTopic)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	askID := seedAsk(t, database, "T-1", model.Actor{Kind: "session", ID: "session-asker"}, "Which region goes first?")
	text := strings.Repeat("a", 1_200_000)
	if int64(len(text)) <= subscriber.MaxPayload() {
		t.Fatalf("an answer of %d bytes fits the server's maximum payload of %d, so it is not refused",
			len(text), subscriber.MaxPayload())
	}
	ask := model.Ask{
		ID: askID, IssueKey: new("T-1"), Question: "Which region goes first?", State: "answered",
		Answer: &model.AskAnswer{User: "alice", Selected: []string{}, Text: &text, At: time.Now().UTC()},
	}
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "ask.answered", Actor: model.Actor{Kind: "session", ID: "session-answerer"},
		Payload: model.AskAnsweredEventPayload{
			AskEventPayload: model.NewAskEventPayload(ask, model.ReferenceChanges{}, ""),
			NamedTargets:    named,
		},
	})
	stop := run(t, database, client, broker)
	defer stop()

	waitFor(t, "the event marked published", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	_, payload := eventPayload(t, received, controllerTopic)
	if payload["payload_omitted"] != true {
		t.Fatalf("the copy does not say its payload was left out, so it is no stand-in: %v", payload["payload_omitted"])
	}
	if _, kept := payload["answer"]; kept {
		t.Fatalf("the stand-in kept the answer NATS refused, so it is refused too")
	}
	listed, _ := payload["named_targets"].([]any)
	kept := make([]string, 0, len(listed))
	for _, target := range listed {
		route, _ := target.(string)
		kept = append(kept, route)
	}
	if !slices.Equal(kept, named) {
		t.Fatalf("the stand-in's named_targets is %v, want the answer's %d parties whole and in order: %v",
			payload["named_targets"], len(named), named)
	}
	// Everything the outbox published was answered before the event was marked published, so the
	// server has queued it to the subscriber ahead of the PONG this flush waits for.
	flushSubscriber(t, subscriber)
	select {
	case message := <-unaddressed:
		t.Fatalf("a session the answer does not name received %q", message.Data)
	default:
	}
}
