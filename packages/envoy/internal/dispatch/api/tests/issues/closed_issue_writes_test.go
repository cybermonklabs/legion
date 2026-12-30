//go:build testhooks

package issues_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
)

func assertCreatedOnClosedIssue(t *testing.T, name string, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusCreated {
		t.Fatalf("%s on a closed issue: status=%d body=%s", name, response.Code, response.Body.String())
	}
	if !strings.Contains(response.Body.String(), `"issue_status":"done"`) {
		t.Fatalf("%s on a closed issue: advice does not report the done status: %s", name, response.Body.String())
	}
}

func TestClosedIssueTakesCommentsAndMessagesFromPeopleAndAgents(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Closed conversation", "before")
	apitest.CloseIssue(t, handler, issue.Key)

	person := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "A person's comment after the close.",
	}, "alice")
	assertCreatedOnClosedIssue(t, "a person's comment", person)
	agent := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "An agent's comment after the close.", "actor": apitest.SessionActor(),
	})
	assertCreatedOnClosedIssue(t, "an agent's comment", agent)
	reply := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "An agent's reply in the person's thread.", "reply_to": apitest.DecodeBody[model.Comment](t, person).ID,
		"actor": apitest.SessionActor(),
	})
	assertCreatedOnClosedIssue(t, "an agent's thread reply", reply)

	personMessage := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "A person's message after the close.",
	}, "alice")
	assertCreatedOnClosedIssue(t, "a person's message", personMessage)
	agentMessage := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "An agent's message after the close.", "actor": apitest.SessionActor(),
	})
	assertCreatedOnClosedIssue(t, "an agent's message", agentMessage)
	threadReply := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "A person's reply in the agent's thread.", "in_reply_to": apitest.DecodeBody[model.Message](t, agentMessage).ID,
	}, "alice")
	assertCreatedOnClosedIssue(t, "a person's message reply", threadReply)

	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	body := events.Body.String()
	if events.Code != http.StatusOK || strings.Count(body, `"type":"comment.created"`) != 3 ||
		strings.Count(body, `"type":"message.created"`) != 2 || strings.Count(body, `"type":"message.answered"`) != 1 {
		t.Fatalf("closed issue's events: status=%d body=%s, want three comments, two messages and a reply", events.Code, body)
	}
}

func TestClosedIssueMessageReachesOnlyItsAuthorizedAssigneeOrDefault(t *testing.T) {
	t.Parallel()
	const unreachable = "never-signed-in@example.com"
	for _, tc := range []struct {
		name, assignee, defaultAssignee, want string
		revokeAssignee                        bool
	}{
		{name: "issue assignee", assignee: apitest.MentionBob, defaultAssignee: apitest.MentionCarol, want: apitest.MentionBob},
		{name: "unassigned issue", defaultAssignee: apitest.MentionCarol, want: apitest.MentionCarol},
		{name: "unreachable assignee", assignee: unreachable, defaultAssignee: apitest.MentionCarol, want: apitest.MentionCarol},
		{name: "access revoked before enrollment", assignee: apitest.MentionBob, defaultAssignee: apitest.MentionCarol, want: apitest.MentionCarol, revokeAssignee: true},
		{name: "neither recipient reachable", assignee: unreachable, defaultAssignee: unreachable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newAssigneeMessageRig(t)
			key := rig.Issue(t, nil, "", "done")
			apitest.SeedExec(t, rig.Database, "set the issue assignee",
				`update issues set assignee = nullif($1, '') where key = $2`, tc.assignee, key)
			apitest.SeedExec(t, rig.Database, "set the project default",
				`update projects set default_assignee = $1 where key = $2`, tc.defaultAssignee, apitest.BrokerTestProject)
			path := "/api/v2/issues/" + key + "/messages"
			sender := rig.Credential(t, apitest.LegionDaemonToken)
			plain := sender.Send(t, http.MethodPost, path, map[string]any{"body": "Ordinary unaddressed message."})
			assertCreatedOnClosedIssue(t, "an ordinary message", plain)
			normal := apitest.DecodeBody[model.Message](t, plain)
			if normal.Target != nil || len(normal.Deliveries) != 0 || strings.Contains(plain.Body.String(), `"notify_assignee"`) {
				t.Fatalf("the ordinary message unexpectedly targets a recipient: %+v", normal)
			}
			if !strings.Contains(plain.Body.String(), `"write_recipients"`) {
				t.Fatalf("the ordinary message must report its write recipients: %s", plain.Body.String())
			}
			for _, person := range []string{apitest.MentionBob, apitest.MentionCarol} {
				requireAssigneeThreadRows(t, rig, person, normal.ID, 0)
			}
			if tc.revokeAssignee {
				apitest.SeedExec(t, rig.Database, "make issue access depend on a project grant",
					`update projects set visibility = 'private' where key = $1`, apitest.BrokerTestProject)
				for _, person := range []string{apitest.MentionBob, apitest.MentionCarol} {
					apitest.SeedExec(t, rig.Database, "grant the proposed recipient project access", `
						insert into project_access (project_key, principal_kind, principal, added_by)
						values ($1, 'person', $2, '{"kind":"user","id":"alice"}')`, apitest.BrokerTestProject, person)
				}
				apitest.SeedExec(t, rig.Database, "revoke the primary recipient's grant after the message insert", `
					create function test_revoke_assignee() returns trigger language plpgsql as $$
					begin
						delete from project_access a
						using issues i
						where i.key = new.issue_key and a.project_key = i.project_key
						  and a.principal_kind = 'person' and a.principal = i.assignee;
						return new;
					end $$;
					create trigger test_revoke_assignee after insert on messages
					for each row execute function test_revoke_assignee()`)
			}
			const text = "Who can repair the failed check on this closed issue?"
			caller, requestKey := testserver.NewBrokerCaller(t), uuid.NewString()
			const token = "closed-issue-recipient-test"
			rig.Broker.Says(token, testserver.LiveDaemonToken(caller.Jkt))
			send := func() *httptest.ResponseRecorder {
				req := caller.Presenting(t, http.MethodPost, path, token, map[string]any{
					"body": text, "notify_assignee": true, "actor": apitest.DaemonSessionOf(apitest.BrokerTestProject),
				})
				req.Header.Set(contracts.IdempotencyKeyHeader, requestKey)
				return rig.Serve(req)
			}
			sent := send()
			if tc.want == "" {
				if sent.Code != http.StatusBadRequest || !strings.Contains(sent.Body.String(), "neither the issue assignee nor the project default is reachable") {
					t.Fatalf("the unaddressable message answered %d, want a refusal explaining the missing recipient: %s", sent.Code, sent.Body.String())
				}
				var messages int
				if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from messages where issue_key = $1 and body = $2`, key, text).
					Scan(&messages); err != nil || messages != 0 {
					t.Fatalf("the refused message left %d writes, want none: %v", messages, err)
				}
				return
			}
			assertCreatedOnClosedIssue(t, "a message for the accountable person", sent)
			message := apitest.DecodeBody[model.Message](t, sent)
			for _, person := range []string{apitest.MentionBob, apitest.MentionCarol} {
				if person != tc.want {
					requireAssigneeThreadRows(t, rig, person, message.ID, 0)
					continue
				}
				requireAssigneeThreadRows(t, rig, person, message.ID, 1)
				rows := unreadAssigneeThreads(t, rig.Handler, person)
				if len(rows) != 1 || rows[0].ThreadID != message.ID || !rows[0].Unread || rows[0].Reply.FirstLine != text {
					t.Fatalf("the accountable person %s's Inbox returned %+v, want the exact unread message %s", person, rows, message.ID)
				}
			}
			if tc.want == apitest.MentionBob {
				apitest.SeedExec(t, rig.Database, "reassign the issue after delivery",
					`update issues set assignee = $1 where key = $2`, apitest.MentionCarol, key)
			}
			replay := send()
			assertCreatedOnClosedIssue(t, "the same keyed message", replay)
			type receipt struct {
				ID             string `json:"id"`
				NotifyAssignee bool   `json:"notify_assignee"`
			}
			for _, response := range []struct {
				name string
				*httptest.ResponseRecorder
			}{{"initial response", sent}, {"keyed replay", replay}} {
				answer := apitest.DecodeBody[receipt](t, response.ResponseRecorder)
				if answer.ID != message.ID || !answer.NotifyAssignee {
					t.Errorf("%s must confirm delivery of %s: %s", response.name, message.ID, response.Body.String())
				}
				if strings.Contains(response.Body.String(), tc.want) {
					t.Errorf("%s exposes the Inbox recipient: %s", response.name, response.Body.String())
				}
			}
			if logins := closedIssueMessageThreadLogins(t, rig, key, "message.created", message.ID); slices.Contains(logins, tc.want) {
				t.Errorf("issue events expose the Inbox recipient: %v", logins)
			}
			requireAssigneeThreadRows(t, rig, tc.want, message.ID, 1)
			if tc.want == apitest.MentionBob {
				requireAssigneeThreadRows(t, rig, apitest.MentionCarol, message.ID, 0)
			}
		})
	}
}

func TestOnlyTheProjectDaemonCanUseTheKeyForAnAssigneeMessage(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			rig := testserver.NewLegionStatusRig(t)
			apitest.SeedPeople(t, rig.Database, apitest.MentionBob)
			issue := rig.Issue(t, nil, "", "done")
			apitest.SeedExec(t, rig.Database, "assign the closed issue", `update issues set assignee = $1 where key = $2`, apitest.MentionBob, issue)
			path := "/api/" + version + "/issues/" + issue + "/messages"
			caller := testserver.NewBrokerCaller(t)
			const token = "test-daemon-notifying-assignee"
			rig.Broker.Says(token, testserver.LiveDaemonToken(caller.Jkt))
			input := map[string]any{"body": "Who can repair the failed check?", "notify_assignee": true, "actor": apitest.DaemonSessionOf(apitest.BrokerTestProject)}
			signed := func(key string) *httptest.ResponseRecorder {
				req := caller.Presenting(t, http.MethodPost, path, token, input)
				req.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.Serve(req)
			}
			browser := func(key string, payload any) *httptest.ResponseRecorder {
				req := apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, path, payload, "", ""), apitest.BrokerTestPerson)
				req.Header.Set(contracts.IdempotencyKeyHeader, key)
				return rig.Serve(req)
			}
			assertBrowserRefused := func(answer *httptest.ResponseRecorder) {
				t.Helper()
				if answer.Code != http.StatusBadRequest || answer.Header().Get(contracts.IdempotencyReplayedHeader) != "" ||
					!strings.Contains(answer.Body.String(), "only the issue project's daemon") {
					t.Errorf("browser obtained the daemon's receipt or key status: %d %s", answer.Code, answer.Body.String())
				}
			}
			assertDaemonSent := func(key string) {
				t.Helper()
				answer := signed(key)
				if answer.Code != http.StatusCreated || !strings.Contains(answer.Body.String(), `"notify_assignee":true`) {
					t.Errorf("browser prevented the daemon's keyed send: %d %s", answer.Code, answer.Body.String())
				}
			}
			before := uuid.NewString()
			assertBrowserRefused(browser(before, input))
			assertDaemonSent(before)
			after := uuid.NewString()
			assertDaemonSent(after)
			assertBrowserRefused(browser(after, input))
			same := uuid.NewString()
			assertCreatedOnClosedIssue(t, "a browser's ordinary message", browser(same, map[string]string{"body": "Ordinary message."}))
			assertDaemonSent(same)
		})
	}
}

func TestPrivateAssigneeEnrollmentIsNotNamedInLaterReplies(t *testing.T) {
	t.Parallel()
	rig := newAssigneeMessageRig(t)
	issue := rig.Issue(t, nil, "", "done")
	apitest.SeedExec(t, rig.Database, "assign the issue", `update issues set assignee = $1 where key = $2`, apitest.MentionBob, issue)
	path := "/api/v1/issues/" + issue + "/messages"
	open := func() string {
		t.Helper()
		opened := rig.Credential(t, apitest.LegionDaemonToken).Send(t, http.MethodPost, path,
			map[string]any{"body": "Who can repair the failed check?", "notify_assignee": true})
		assertCreatedOnClosedIssue(t, "the daemon's repair question", opened)
		return apitest.DecodeBody[model.Message](t, opened).ID
	}
	reply := func(root, login, text, key string) *httptest.ResponseRecorder {
		t.Helper()
		input := map[string]any{"body": text, "in_reply_to": root}
		request := apitest.NewDispatchRequest(t, http.MethodPost, path, input, login)
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		response := rig.Serve(request)
		assertCreatedOnClosedIssue(t, "a person's reply", response)
		return response
	}
	assertAudience := func(response *httptest.ResponseRecorder, person string, visible bool) {
		t.Helper()
		answer := apitest.DecodeBody[struct {
			ID         string                `json:"id"`
			Recipients model.WriteRecipients `json:"write_recipients"`
		}](t, response)
		named := slices.ContainsFunc(answer.Recipients.Items, func(recipient model.WriteRecipient) bool {
			return recipient.Kind == "person" && recipient.ID == person
		})
		if named != visible {
			t.Errorf("reply receipt for %s names %s: %t, want %t", answer.ID, person, named, visible)
		}
		logins := closedIssueMessageThreadLogins(t, rig, issue, "message.answered", answer.ID)
		if named := slices.Contains(logins, person); named != visible {
			t.Errorf("public reply event for %s names %s: %t, want %t", answer.ID, person, named, visible)
		}
	}
	root := open()
	const question = "Please check the fix, " + apitest.CarolLink + "."
	key := uuid.NewString()
	first := reply(root, apitest.BrokerTestPerson, question, key)
	assertAudience(first, apitest.MentionBob, false)
	assertAudience(first, apitest.MentionCarol, true)
	unread := unreadAssigneeThreads(t, rig.Handler, apitest.MentionBob)
	firstMessage := apitest.DecodeBody[model.Message](t, first)
	if len(unread) != 1 || unread[0].ThreadID != root || unread[0].Reply.ID != firstMessage.ID {
		t.Fatalf("the privately enrolled person's Inbox has %+v, want the new reply to %s", unread, root)
	}
	if marked := apitest.MarkThreadRead(t, rig.Handler, apitest.MentionBob, root, firstMessage.CreatedAt); marked.Code != http.StatusNoContent {
		t.Fatalf("mark the private reply read: %d %s", marked.Code, marked.Body.String())
	}
	if unread := unreadAssigneeThreads(t, rig.Handler, apitest.MentionBob); len(unread) != 0 {
		t.Errorf("the recipient still has unread replies after marking the private thread read: %+v", unread)
	}
	events, payloads := apitest.ReadEventLogPage(t, rig.Handler, "")
	mark := slices.IndexFunc(events, func(event apitest.EventLogRow) bool { return event.Type == "user_thread_state.updated" })
	if mark < 0 {
		t.Fatal("the project event log has no thread read mark")
	}
	var written struct {
		Payload model.UserThreadStateEventPayload `json:"payload"`
	}
	if err := json.Unmarshal(payloads[events[mark].ID], &written); err != nil {
		t.Fatal(err)
	}
	if written.Payload.Login != apitest.MentionBob || written.Payload.ThreadID != "" {
		t.Errorf("private thread read mark = %+v, want a refresh for the recipient without the thread ID", written.Payload)
	}
	reply(root, apitest.MentionBob, "I will repair the check.", "")
	assertAudience(reply(root, apitest.BrokerTestPerson, "Thanks for taking it.", ""), apitest.MentionBob, true)
	replayed := reply(root, apitest.BrokerTestPerson, question, key)
	if replayed.Header().Get(contracts.IdempotencyReplayedHeader) == "" ||
		apitest.DecodeBody[model.Message](t, replayed).ID != firstMessage.ID {
		t.Fatalf("the earlier reply did not replay: %s", replayed.Body.String())
	}
	assertAudience(replayed, apitest.MentionBob, false)

	root = open()
	assertAudience(reply(root, apitest.BrokerTestPerson, "Please check the fix, "+apitest.BobLink+".", ""), apitest.MentionBob, true)
}

func newAssigneeMessageRig(t *testing.T) *testserver.LegionStatusRig {
	t.Helper()
	rig := testserver.NewLegionStatusRig(t)
	api.ServerDepsForTest(rig.Served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: rig.Database}, ids)
	}
	apitest.SeedPeople(t, rig.Database, apitest.MentionBob, apitest.MentionCarol)
	return rig
}

func requireAssigneeThreadRows(t *testing.T, rig *testserver.LegionStatusRig, login, thread string, want int) {
	t.Helper()
	var got int
	err := rig.Database.Pool.QueryRow(t.Context(), `
		select count(*) from user_threads where login = $1 and thread_id = $2
	`, login, thread).Scan(&got)
	if err != nil {
		t.Fatalf("count %s's stored rows for %s: %v", login, thread, err)
	}
	if got != want {
		t.Errorf("%s has %d stored rows for thread %s, want %d", login, got, thread, want)
	}
}

func unreadAssigneeThreads(t *testing.T, handler http.Handler, login string) []displaymodel.MyReplyRow {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/threads?state=unread", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's unread threads: %d %s", login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[struct {
		Items []displaymodel.MyReplyRow `json:"items"`
	}](t, response).Items
}

func closedIssueMessageThreadLogins(t *testing.T, rig *testserver.LegionStatusRig, issue, kind, id string) []string {
	t.Helper()
	response := rig.AsPerson(t, http.MethodGet, "/api/v1/issues/"+issue+"/events", nil)
	if response.Code != http.StatusOK {
		t.Fatalf("read issue events: %d %s", response.Code, response.Body.String())
	}
	type messageEvent struct {
		Type    string `json:"type"`
		Payload struct {
			ID           string   `json:"id"`
			ThreadLogins []string `json:"thread_logins"`
		} `json:"payload"`
	}
	for _, event := range apitest.DecodeBody[[]messageEvent](t, response) {
		if event.Type == kind && event.Payload.ID == id {
			return event.Payload.ThreadLogins
		}
	}
	t.Fatalf("issue events do not contain %s for message %s", kind, id)
	return nil
}

func TestClosedIssueDeliversACommentMentionItsRetryAndTheAgentsReply(t *testing.T) {
	t.Parallel()
	clock := clocktest.Held()
	listener, sends := apitest.ClosedIssueListenerOn(t, clock.Now)
	handler, database := testserver.NewTargetedMessageHandlerOn(t, listener.URL, clock)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Closed mention", "before")
	apitest.CloseIssue(t, handler, issue.Key)

	created := apitest.PostMentionedComment(t, handler, issue.Key, map[string]any{
		"body": "Look at this after the close.", "mentions": []map[string]any{{"target": "session:s1"}},
	})
	assertCreatedOnClosedIssue(t, "a mentioning comment", created)
	comment := apitest.DecodeMentionedComment(t, created)
	if len(comment.Deliveries) != 1 || comment.Deliveries[0].State != "pending" || comment.Deliveries[0].Attempt != 1 ||
		comment.Deliveries[0].SessionID != nil {
		t.Fatalf("closed issue's mention delivery = %#v, want attempt 1 pending, naming no session yet", comment.Deliveries)
	}
	if settled := testserver.SettledCommentDeliveries(t, database, comment.ID); len(settled) != 1 || settled[0].State != "sent" {
		t.Fatalf("closed issue's mention attempts = %#v, want attempt 1 sent", settled)
	}
	if got := apitest.CommentAttemptRow(t, database, comment.ID, "session:s1", 1); !strings.HasPrefix(got, "sent/") {
		t.Fatalf("closed issue's mention attempt row = %q, want it recorded as sent", got)
	}

	retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/deliveries",
		map[string]any{"delivery": "steer"}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry a mention on a closed issue: status=%d body=%s", retry.Code, retry.Body.String())
	}
	if attempt := apitest.DecodeBody[apitest.CommentDeliveryRead](t, retry); attempt.Attempt != 2 {
		t.Fatalf("closed issue's mention retry = %#v, want its own attempt 2", attempt)
	}
	if state := testserver.AwaitAttemptSettled(t, database, comment.ID, "session:s1", 2); state != "sent" {
		t.Fatalf("closed issue's mention retry settled %s, want attempt 2 sent", state)
	}
	if got := sends.Load(); got != 2 {
		t.Fatalf("listener sends = %d, want the first attempt and the retry", got)
	}

	answered := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 2, "target": "session:s1",
		"body": "Answered on the closed issue.",
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("agent's reply to a mention on a closed issue: status=%d body=%s", answered.Code, answered.Body.String())
	}
	if reply := apitest.DecodeBody[model.Comment](t, answered); reply.ReplyTo == nil || *reply.ReplyTo != comment.ID {
		t.Fatalf("agent's reply = %#v, want it in the mentioning comment's thread", reply)
	}
	if got := apitest.CommentAttemptRow(t, database, comment.ID, "session:s1", 2); !strings.HasPrefix(got, "sent/") {
		t.Fatalf("answered retry attempt row = %q, want it sent and answered", got)
	}
}

func TestClosedIssueDeliversAMessageItsRetryAndTheAgentsReply(t *testing.T) {
	t.Parallel()
	listener, sends := apitest.ClosedIssueListener(t)
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Closed message", "before")
	apitest.CloseIssue(t, handler, issue.Key)

	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages", map[string]any{
		"body": "Did this ship?", "target": "session:s1", "delivery": "btw",
	}, "alice")
	assertCreatedOnClosedIssue(t, "a targeted message", created)
	message := apitest.DecodeBody[model.Message](t, created)
	if len(message.Deliveries) != 1 || message.Deliveries[0].Attempt != 1 || message.Deliveries[0].State != "sent" ||
		message.Deliveries[0].SessionID != "s1" {
		t.Fatalf("closed issue's message delivery = %#v, want attempt 1 sent to s1", message.Deliveries)
	}

	retry := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/deliveries",
		map[string]any{"delivery": "steer"}, "alice")
	if retry.Code != http.StatusCreated {
		t.Fatalf("retry a message on a closed issue: status=%d body=%s", retry.Code, retry.Body.String())
	}
	if attempt := apitest.DecodeBody[model.MessageDelivery](t, retry); attempt.Attempt != 2 || attempt.State != "sent" {
		t.Fatalf("closed issue's message retry = %#v, want attempt 2 sent", attempt)
	}
	if got := sends.Load(); got != 2 {
		t.Fatalf("listener sends = %d, want the first attempt and the retry", got)
	}

	answered := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/messages/"+message.ID+"/reply", map[string]any{
		"actor": map[string]any{"kind": "session", "id": "s1"}, "attempt": 2, "body": "It shipped.",
	})
	if answered.Code != http.StatusCreated {
		t.Fatalf("agent's reply to a message on a closed issue: status=%d body=%s", answered.Code, answered.Body.String())
	}
	if reply := apitest.DecodeBody[model.Message](t, answered); reply.InReplyTo == nil || *reply.InReplyTo != message.ID {
		t.Fatalf("agent's reply = %#v, want it in the message's thread", reply)
	}
}

func TestClosedIssueTakesAnAnchoredCommentAndItsThread(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Closed anchors", "before the close")
	earlier := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Settled before the close.", "anchor": map[string]any{"artifact": "spec", "quote": "close"},
	}, "alice")
	if earlier.Code != http.StatusCreated {
		t.Fatalf("anchored comment before the close: status=%d body=%s", earlier.Code, earlier.Body.String())
	}
	resolvedRoot := apitest.DecodeBody[model.Comment](t, earlier)
	if resolved := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+resolvedRoot.ID+"/resolve", map[string]any{}, "alice"); resolved.Code != http.StatusOK {
		t.Fatalf("resolve before the close: status=%d body=%s", resolved.Code, resolved.Body.String())
	}
	apitest.CloseIssue(t, handler, issue.Key)

	anchored := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "About this line, after the close.", "anchor": map[string]any{"artifact": "spec", "quote": "before"},
	}, "alice")
	assertCreatedOnClosedIssue(t, "an anchored comment", anchored)
	root := apitest.DecodeBody[model.Comment](t, anchored)
	if root.Anchor == nil || root.Anchor.ArtifactID != issue.PrimaryArtifactID || root.Anchor.Quote != "before" || root.Anchor.MarkID == "" {
		t.Fatalf("anchored comment's anchor = %#v, want a mark on the spec's quote", root.Anchor)
	}
	threadReply := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "An agent's reply in the anchored thread.", "reply_to": root.ID, "actor": apitest.SessionActor(),
	})
	assertCreatedOnClosedIssue(t, "a reply in an anchored thread", threadReply)
	if reply := apitest.DecodeBody[model.Comment](t, threadReply); reply.ReplyTo == nil || *reply.ReplyTo != root.ID {
		t.Fatalf("anchored thread reply = %#v, want it under the anchored comment", reply)
	}

	reopening := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Not settled after all.", "reply_to": resolvedRoot.ID,
	}, "alice")
	assertCreatedOnClosedIssue(t, "a reply to a resolved anchored comment", reopening)
	read := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+resolvedRoot.ID, nil, "alice")
	if read.Code != http.StatusOK || apitest.DecodeBody[model.Comment](t, read).Resolved {
		t.Fatalf("resolved root after a reply on the closed issue: status=%d body=%s, want it reopened", read.Code, read.Body.String())
	}
	events := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/events", nil, "alice")
	if !strings.Contains(events.Body.String(), `"type":"comment.reopened"`) {
		t.Fatalf("closed issue's events = %s, want the reply's comment.reopened", events.Body.String())
	}
}

func TestClosedIssueStillRefusesEveryOtherWriteUntilReopened(t *testing.T) {
	t.Parallel()
	listener, _ := apitest.ClosedIssueListener(t)
	handler, _ := testserver.NewTargetedMessageHandler(t, listener.URL)
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", "Closed for other writes", "before")
	ask := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Open ask", "actor": apitest.SessionActor(),
	})
	if ask.Code != http.StatusCreated {
		t.Fatalf("ask before the close: status=%d body=%s", ask.Code, ask.Body.String())
	}
	askID := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, ask).ID
	comment := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Open comment",
	}, "alice")
	if comment.Code != http.StatusCreated {
		t.Fatalf("comment before the close: status=%d body=%s", comment.Code, comment.Body.String())
	}
	commentID := apitest.DecodeBody[model.Comment](t, comment).ID
	apitest.CloseIssue(t, handler, issue.Key)

	apitest.AssertRefusedOnClosedIssue(t, "a new ask", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Later ask", "actor": apitest.SessionActor(),
	}))
	apitest.AssertRefusedOnClosedIssue(t, "a suggestion", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "Replace before.", "anchor": map[string]any{"artifact": "spec", "quote": "before"},
		"suggestion": map[string]string{"replace_with": "after"}, "actor": apitest.SessionActor(),
	}))
	apitest.AssertRefusedOnClosedIssue(t, "a document edit", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}}, "actor": apitest.SessionActor(),
	}))
	apitest.AssertRefusedOnClosedIssue(t, "an upload", apitest.MultipartRequest(t, handler, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]string{
		"name": "later.md",
	}, "later.md", "text/markdown", []byte("later"), "alice"))
	apitest.AssertRefusedOnClosedIssue(t, "a claim", apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/claim", map[string]any{
		"actor": apitest.ClaimActorBody("s1", "Implementer"),
	}))
	apitest.AssertRefusedOnClosedIssue(t, "an ask answer", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{}, "alice"))
	apitest.AssertRefusedOnClosedIssue(t, "a comment resolve", apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+commentID+"/resolve", map[string]any{}, "alice"))

	text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", nil, "alice")
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), `"markdown":"before\n"`) {
		t.Fatalf("closed issue's spec after the refused writes: status=%d body=%s, want it unchanged", text.Code, text.Body.String())
	}

	reopened := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "todo"}, "alice")
	if reopened.Code != http.StatusOK || !strings.Contains(reopened.Body.String(), `"closed_at":null`) {
		t.Fatalf("reopen the closed issue: status=%d body=%s", reopened.Code, reopened.Body.String())
	}
	if created := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Reopened ask", "actor": apitest.SessionActor(),
	}); created.Code != http.StatusCreated {
		t.Fatalf("ask after reopen: status=%d body=%s", created.Code, created.Body.String())
	}
}
