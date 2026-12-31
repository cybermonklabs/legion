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
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func widestText(t *testing.T, units int) string {
	t.Helper()
	const head, tail = "HEAD:", ":TAIL"
	text := head + strings.Repeat("あ", units-len(head)-len(tail)) + tail
	if got := len(utf16.Encode([]rune(text))); got != units {
		t.Fatalf("the text is %d UTF-16 units, want %d", got, units)
	}
	return text
}

func capBody(t *testing.T) string {
	t.Helper()
	return widestText(t, contracts.DispatchEventBodyMax)
}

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

func TestRunDeliversTheWidestAnsweredAskThroughNATS(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	client, subscriber, _ := grantedNATS(t, "notifications.dispatch.>", "_INBOX.>", "$JS.API.>")
	issueTopic := "notifications.dispatch.issue.T-1.ask.answered"
	received := subscribe(t, subscriber, issueTopic)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	label := widestText(t, 1_000)
	question := widestText(t, contracts.DispatchEventBodyMax-1_000)
	answer := capBody(t)
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "ask.answered", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: answeredPayload(model.Ask{
			ID: "5a660655-04ad-4ce0-8a9b-93dd03c412b7", IssueKey: new("T-1"),
			Question: question, State: "answered",
			Options: []model.AskOption{{Label: label}},
			Answer:  &model.AskAnswer{User: "alice", Selected: []string{label}, Text: &answer},
		}),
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
		Payload: answeredPayload(model.Ask{ID: askID, IssueKey: new("T-1"), Question: "Ship it?", State: "answered"}),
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
		IssueKey: new("T-1"), Type: "comment.created", Payload: model.CommentEventPayload{Comment: model.Comment{Body: body}},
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

func TestRunPublishesAStandInForADocumentVersionNATSRefuses(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	client, subscriber, _ := grantedNATS(t, "notifications.dispatch.>", "_INBOX.>", "$JS.API.>")
	issueTopic := "notifications.dispatch.issue.T-1.artifact.version"
	received := subscribe(t, subscriber, issueTopic)
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	const artifactID = "3d0c7a52-8f1e-4b6a-9c2d-5e7f1a3b9c40"
	body := strings.Repeat("The goal holds.\n\n", 58_000)
	summary := strings.Repeat("s", 300)
	payload := docs.ArtifactVersionEventPayload(artifactID, "goal-check.md", model.Version{
		Number: 2, Named: true, Summary: &summary, Authors: []model.Actor{{Kind: "user", ID: "alice"}}, CreatedAt: time.Date(2026, 12, 24, 17, 0, 0, 0, time.UTC),
	}, &body, nil, model.ReferenceChanges{})
	if encoded, err := json.Marshal(payload); err != nil {
		t.Fatal(err)
	} else if len(body) > 1<<20 || int64(len(encoded)) <= subscriber.MaxPayload() {
		t.Fatalf("a body of %d bytes encodes to a payload of %d bytes against the server's maximum of %d, want a body a document holds whose payload the server refuses",
			len(body), len(encoded), subscriber.MaxPayload())
	}
	if encoded, err := json.Marshal(payload.Version); err != nil || len(encoded) <= model.StandInFieldBytes {
		t.Fatalf("the version encodes to %d bytes (%v), want more than the %d a stand-in keeps of a field whole",
			len(encoded), err, model.StandInFieldBytes)
	}
	event := appendEvent(t, database, broker, model.Event{
		IssueKey: new("T-1"), Type: "artifact.version", Actor: model.Actor{Kind: "user", ID: "alice"}, Payload: payload,
	})
	stop := run(t, database, client, broker)
	defer stop()

	waitFor(t, "the event marked published", func() bool {
		return publishedAt(t, database, event.ID) != nil
	})
	envelope, carried := eventPayload(t, received, issueTopic)
	if want := "dispatch-" + strconv.FormatInt(event.ID, 10); envelope.EventID != want {
		t.Fatalf("the stand-in's event id is %q, want %q", envelope.EventID, want)
	}
	if carried["payload_omitted"] != true {
		t.Fatalf("the stand-in does not say its payload was left out: %v", carried)
	}
	if _, kept := carried["body"]; kept {
		t.Fatalf("the stand-in kept the body NATS refused, so it is refused too")
	}
	version, _ := carried["version"].(map[string]any)
	if carried["artifact_id"] != artifactID || carried["name"] != "goal-check.md" || version["number"] != float64(2) || version["created_at"] != "2026-12-24T17:00:00Z" {
		t.Fatalf("the stand-in dropped a short field that names the document, its version's number or its time: %v", carried)
	}
	if _, kept := version["summary"]; kept {
		t.Fatalf("the stand-in kept the version's %d-character summary, a member past the %d bytes it keeps: %v", len(summary), model.StandInFieldBytes, version)
	}
	request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/v1/events/log?after=%d&limit=1", event.ID-1), nil)
	request.Header.Set("X-Dispatch-User", "alice")
	response := httptest.NewRecorder()
	answerRoute(t, database, broker).ServeHTTP(response, request)
	var logged []struct {
		ID      int64 `json:"id"`
		Payload struct {
			ArtifactID string `json:"artifact_id"`
			Body       string `json:"body"`
		} `json:"payload"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &logged) != nil {
		t.Fatalf("read event %d from the event log: status=%d body=%.200s", event.ID, response.Code, response.Body.String())
	}
	if len(logged) != 1 || logged[0].ID != event.ID || logged[0].Payload.ArtifactID != artifactID || logged[0].Payload.Body != body {
		t.Fatalf("the event log's read after %d holds %d events, want event %d of document %s with its body of %d bytes whole",
			event.ID-1, len(logged), event.ID, artifactID, len(body))
	}
}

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
	if encoded, err := json.Marshal(owners); err != nil || len(encoded) <= model.StandInFieldBytes {
		t.Fatalf("the ask's %d sessions encode to %d bytes (%v), want more than the %d a stand-in keeps of another field",
			len(owners), len(encoded), err, model.StandInFieldBytes)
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

func TestRunStandInKeepsTheDocumentOfADocumentAsksReplyWholeThroughNATS(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	client, subscriber, _ := grantedNATS(t, "notifications.dispatch.>", "_INBOX.>", "$JS.API.>")
	broker := events.NewBroker()
	seedIssue(t, database, "T-1", nil)
	alice := model.Actor{Kind: "user", ID: "alice"}
	slug := strings.TrimSuffix(strings.Repeat("design-notes-for-the-queue-", 11), "-")
	if encoded, err := json.Marshal(slug); err != nil || len(encoded) <= model.StandInFieldBytes {
		t.Fatalf("the slug encodes to %d bytes (%v), want more than the %d a stand-in keeps of another field",
			len(encoded), err, model.StandInFieldBytes)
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
	if encoded, err := json.Marshal(named); err != nil || len(encoded) <= model.StandInFieldBytes {
		t.Fatalf("the answer's %d named parties encode to %d bytes (%v), want more than the %d a stand-in keeps of another field",
			len(named), len(encoded), err, model.StandInFieldBytes)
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
	flushSubscriber(t, subscriber)
	select {
	case message := <-unaddressed:
		t.Fatalf("a session the answer does not name received %q", message.Data)
	default:
	}
}
