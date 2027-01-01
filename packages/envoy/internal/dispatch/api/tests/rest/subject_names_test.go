//go:build testhooks

package rest_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

// TestEachReaderOfARecordedNameReadsBothForms plants one session's delivery on each form of its
// name, each on a server of its own: a person's comment whose comment.created event the outbox
// recorded under the session's old-form agent subject, under its form under project TEST or on
// Dispatch's form. The catch-up pass (store.CatchUpRecipients) writes the row of event_recipients
// that the answers read finds it by. GET /api/v2/agents/{session_id}/answers lists the comment and
// answers each the same.
func TestEachReaderOfARecordedNameReadsBothForms(t *testing.T) {
	t.Parallel()
	const session = "s-named"
	comment := uuid.NewString()
	now := time.Now().UTC().Truncate(time.Second)
	from, at := now.Add(-24*time.Hour), now.Add(-time.Hour)
	var readings []string
	forms := []string{contracts.LegacyAgentSubject(session), contracts.AgentSubject("TEST", session), native.DispatchAgentPrefix + "TEST." + session}
	for _, form := range forms {
		handler, database := testserver.NewTestHandlerWithStore(t)
		for _, write := range []struct {
			what, statement string
			args            []any
		}{
			{"the projects", `insert into projects (key, name, default_assignee) values ('NAMED', 'Named', 'alice'), ('TEST', 'Test', 'alice')`, nil},
			{"the issue", `insert into issues (key, project_key, number, title, status, created_by, rank)
				values ('NAMED-1', 'NAMED', 1, 'Both forms', 'todo', '{"kind":"user","id":"alice"}', 'U')`, nil},
			{"the comment", `insert into comments (id, issue_key, author, body, created_at)
				values ($1, 'NAMED-1', '{"kind":"user","id":"alice"}', 'Take the flaky test next.', $2)`, []any{comment, at}},
			{"its event", `with written as (
					insert into events (issue_key, seq, type, actor, payload, notify, created_at)
					values ('NAMED-1', 1, 'comment.created', '{"kind":"user","id":"alice"}', jsonb_build_object('id', $1::text), true, $2)
					returning id, created_at
				)
				insert into event_delivery_state (id, published_at, published_destinations) select id, created_at, array['notifications.dispatch.issue.NAMED-1.comment.created', $3::text] from written`, []any{comment, at, form}},
		} {
			if _, err := database.Pool.Exec(context.Background(), write.statement, write.args...); err != nil {
				t.Fatalf("plant %s for %s: %v", write.what, form, err)
			}
		}
		if _, err := database.CatchUpRecipients(t.Context(), model.PersonWordsEventTypesSQL); err != nil {
			t.Fatalf("catch up the recipients of the comment recorded under %s: %v", form, err)
		}
		answers := apitest.DispatchRequest(t, handler, http.MethodGet,
			"/api/v2/agents/"+session+"/answers?from="+from.Format(time.RFC3339), nil, "alice")
		if answers.Code != http.StatusOK {
			t.Fatalf("with the comment recorded under %s: answers %d %s, want 200", form, answers.Code, answers.Body.String())
		}
		listed := apitest.DecodeBody[core.PageForTest[displaymodel.SessionAnswerWithTrees]](t, answers)
		if len(listed.Items) != 1 || listed.Items[0].ID != comment {
			t.Errorf("with the comment recorded under %s, the answers of %s list %+v, want comment %s alone", form, session, listed.Items, comment)
		}
		readings = append(readings, answers.Body.String())
	}
	for index, form := range forms {
		if readings[0] != readings[index] {
			t.Errorf("the answers route answers %s with the comment recorded under %s and %s under %s, want the same",
				readings[0], forms[0], readings[index], form)
		}
	}
}

// TestAStoredCopyKeepsTheOldFormsIdAndOrder holds the copy Dispatch queues for a session no store
// of the listener's holds (queueForUnknownSession) to the id the listener's send route gives the
// same send: bus.ForwardMsgID of the send's dedupe key and the session's old-form agent subject, so
// the stream stores the two as one message.
func TestAStoredCopyKeepsTheOldFormsIdAndOrder(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	publisher, err := envoybustest.Connect([]string{url}, envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatalf("connect Dispatch's publisher: %v", err)
	}
	testcleanup.Add(t, func() { envoybustest.Close(t, publisher) })
	listener := apitest.StoppedAndLive(t)
	handler, database, _ := testserver.NewTakeOverWindowServer(t, testserver.TestServerOptions{EnvoyURL: listener.Url, AgentPublisher: publisher})

	created := apitest.PostAgentMessage(t, handler, "ghost", map[string]any{"body": "Anyone there?", "delivery": "steer"}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("direct message to an unknown session: status=%d body=%s", created.Code, created.Body.String())
	}
	message := apitest.DecodeBody[model.Message](t, created)
	if settled := testserver.QueuedAttempt(t, database, message.ID); settled.State != "queued" {
		t.Fatalf("the settled attempt = %#v, want one queued attempt", settled)
	}
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	subject := contracts.LegacyAgentSubject("ghost")
	info, err := js.StreamInfo(testnatsstream.NotificationsStream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if held := info.State.Subjects[subject]; held != 1 {
		t.Fatalf("the stream holds %d copies on %s, want the one queued copy", held, subject)
	}
	stored, err := js.GetLastMsg(testnatsstream.NotificationsStream, subject)
	if err != nil {
		t.Fatalf("read the queued copy: %v", err)
	}
	want := envoybustest.ForwardMsgID(contracts.AgentSendDedupeKey("ghost", message.ID+":steer"), subject)
	if got := stored.Header.Get(natsgo.MsgIdHdr); got != want {
		t.Errorf("the queued copy is stored under %q, want %q, the id the listener's send route gives the same send", got, want)
	}
}
