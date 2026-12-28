package api

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/testnatsstream"
)

// TestEachReaderOfARecordedNameReadsBothForms plants one session's delivery on each form of its
// name, each on a server of its own: a person's comment whose comment.created event the outbox
// recorded under the session's old-form agent subject, under its form under project TEST or on
// Dispatch's form, beside an event the session wrote, which makes it known. The catch-up pass
// (store.CatchUpRecipients) writes the row of event_recipients that the answers read finds it by.
// GET /api/v1/agents/known and GET /api/v1/agents/{session_id}/answers answer each the same, and
// the answers list the comment.
func TestEachReaderOfARecordedNameReadsBothForms(t *testing.T) {
	t.Parallel()
	const session = "s-named"
	comment := uuid.NewString()
	now := time.Now().UTC().Truncate(time.Second)
	since, at := now.Add(-24*time.Hour), now.Add(-time.Hour)
	type reading struct{ known, answers string }
	var readings []reading
	forms := []string{contracts.LegacyAgentSubject(session), contracts.AgentSubject("TEST", session), native.DispatchAgentPrefix + "TEST." + session}
	for _, form := range forms {
		handler, database := newTestHandlerWithStore(t)
		for _, write := range []struct {
			what, statement string
			args            []any
		}{
			{"the projects", `insert into projects (key, name, default_assignee) values ('NAMED', 'Named', 'alice'), ('TEST', 'Test', 'alice')`, nil},
			{"the issue", `insert into issues (key, project_key, number, title, status, created_by, rank)
				values ('NAMED-1', 'NAMED', 1, 'Both forms', 'todo', '{"kind":"user","id":"alice"}', 'U')`, nil},
			{"the comment", `insert into comments (id, issue_key, author, body, created_at)
				values ($1, 'NAMED-1', '{"kind":"user","id":"alice"}', 'Take the flaky test next.', $2)`, []any{comment, at}},
			{"its event", `insert into events (issue_key, seq, type, actor, payload, notify, created_at, published_at, published_destinations)
				values ('NAMED-1', 1, 'comment.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', $1::text), true, $2, $2,
				        array['notifications.dispatch.issue.NAMED-1.comment.created', $3::text])`, []any{comment, at, form}},
			{"the session's own event", `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
				values ('NAMED-1', 2, 'message.created', jsonb_build_object('kind', 'session', 'id', $1::text), '{}', false, $2)`,
				[]any{session, at}},
		} {
			if _, err := database.Pool.Exec(context.Background(), write.statement, write.args...); err != nil {
				t.Fatalf("plant %s for %s: %v", write.what, form, err)
			}
		}
		if _, err := database.CatchUpRecipients(t.Context(), model.PersonWordsEventTypesSQL); err != nil {
			t.Fatalf("catch up the recipients of the comment recorded under %s: %v", form, err)
		}
		known := dispatchRequest(t, handler, http.MethodGet, knownSessionsPath(session), nil, "alice")
		answers := dispatchRequest(t, handler, http.MethodGet,
			"/api/v1/agents/"+session+"/answers?since="+since.Format(time.RFC3339), nil, "alice")
		if known.Code != http.StatusOK || answers.Code != http.StatusOK {
			t.Fatalf("with the comment recorded under %s: agents known %d %s, answers %d %s, want 200 each",
				form, known.Code, known.Body.String(), answers.Code, answers.Body.String())
		}
		if known := askKnownSessions(t, handler, session); len(known) != 1 || known[0].SessionID != session {
			t.Errorf("with the comment recorded under %s, agents known answers %+v, want %s alone", form, known, session)
		}
		var listed displaymodel.SessionAnswersResponse
		if err := json.Unmarshal(answers.Body.Bytes(), &listed); err != nil {
			t.Fatalf("decode the answers: %v", err)
		}
		if len(listed.Items) != 1 || listed.Items[0].ID != comment {
			t.Errorf("with the comment recorded under %s, the answers of %s list %+v, want comment %s alone", form, session, listed.Items, comment)
		}
		readings = append(readings, reading{known: known.Body.String(), answers: answers.Body.String()})
	}
	for index, form := range forms {
		if readings[0].known != readings[index].known {
			t.Errorf("agents known answers %s with the comment recorded under %s and %s under %s, want the same",
				readings[0].known, forms[0], readings[index].known, form)
		}
		if readings[0].answers != readings[index].answers {
			t.Errorf("the answers route answers %s with the comment recorded under %s and %s under %s, want the same",
				readings[0].answers, forms[0], readings[index].answers, form)
		}
	}
}

// TestAStoredCopyKeepsTheOldFormsIdAndOrder holds the copy Dispatch queues for a session no store
// of the listener's holds (queueForUnknownSession) to the id the listener's send route gives the
// same send: bus.ForwardMsgID of the send's dedupe key and the session's old-form agent subject, so
// the stream stores the two as one message. Dispatch already stores that id, so this records it.
func TestAStoredCopyKeepsTheOldFormsIdAndOrder(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	publisher, err := bus.Connect([]string{url})
	if err != nil {
		t.Fatalf("connect Dispatch's publisher: %v", err)
	}
	testcleanup.Add(t, func() { bustest.Close(t, publisher) })
	listener := stoppedAndLive(t)
	handler, database, _ := newTakeOverWindowServer(t, testServerOptions{envoyURL: listener.url, agentPublisher: publisher})

	created := postAgentMessage(t, handler, "ghost", map[string]any{"body": "Anyone there?", "delivery": "steer"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("direct message to an unknown session: status=%d body=%s", created.Code, created.Body.String())
	}
	message := decodeBody[model.Message](t, created)
	if settled := queuedAttempt(t, database, message.ID); settled.State != "queued" {
		t.Fatalf("the settled attempt = %#v, want one queued attempt", settled)
	}
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	subject := contracts.LegacyAgentSubject("ghost")
	info, err := js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if held := info.State.Subjects[subject]; held != 1 {
		t.Fatalf("the stream holds %d copies on %s, want the one queued copy", held, subject)
	}
	stored, err := js.GetLastMsg(bus.Stream, subject)
	if err != nil {
		t.Fatalf("read the queued copy: %v", err)
	}
	want := bus.ForwardMsgID(contracts.AgentSendDedupeKey("ghost", message.ID+":steer"), subject)
	if got := stored.Header.Get(natsgo.MsgIdHdr); got != want {
		t.Errorf("the queued copy is stored under %q, want %q, the id the listener's send route gives the same send", got, want)
	}
}
