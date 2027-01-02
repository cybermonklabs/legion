//go:build testhooks

package issuestate_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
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

	posts := map[string]string{
		apitest.DecodeBody[model.Comment](t, person).ID:        "a person's comment",
		apitest.DecodeBody[model.Comment](t, agent).ID:         "an agent's comment",
		apitest.DecodeBody[model.Comment](t, reply).ID:         "an agent's thread reply",
		apitest.DecodeBody[model.Message](t, personMessage).ID: "a person's message",
		apitest.DecodeBody[model.Message](t, agentMessage).ID:  "an agent's message",
		apitest.DecodeBody[model.Message](t, threadReply).ID:   "a person's message reply",
	}
	created := map[string]int{}
	for _, event := range apitest.DecodedIssueEvents(t, handler, issue.Key) {
		if id, _ := event.Payload["id"].(string); event.Type == "comment.created" && posts[id] != "" {
			created[posts[id]]++
		}
	}
	for _, name := range posts {
		if created[name] != 1 {
			t.Fatalf("the closed issue's events hold %d comment.created of %s, want one: %v", created[name], name, created)
		}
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
	apitest.AssertRefusedOnClosedIssue(t, "a document edit", apitest.SessionRequest(t, handler, http.MethodPost, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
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

	text := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/artifacts/"+issue.PrimaryArtifactID+"?include=text", nil, "alice")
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

func TestClosedIssueAllowsOnlyLabelRemoval(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)
	const title = "Closed with labels"
	issue := apitest.CreateInteractionIssue(t, handler, "TEST", title, "before")
	path := "/api/v1/issues/" + issue.Key
	originalLabels := []string{"keep", "remove"}
	seed := apitest.DispatchRequest(t, handler, http.MethodPatch, path, map[string]any{"labels": originalLabels}, "alice")
	if seed.Code != http.StatusOK {
		t.Fatalf("set labels before the close: status=%d body=%s", seed.Code, seed.Body.String())
	}
	apitest.CloseIssue(t, handler, issue.Key)

	readIssue := func(t *testing.T) model.Issue {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("read the closed issue: status=%d body=%s", response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response)
	}
	readClosures := func(t *testing.T, response *httptest.ResponseRecorder) []map[string]json.RawMessage {
		t.Helper()
		if response.Code != http.StatusOK {
			t.Fatalf("read the closed issue's events: status=%d body=%s", response.Code, response.Body.String())
		}
		var closures []map[string]json.RawMessage
		for _, event := range apitest.DecodeBody[[]map[string]json.RawMessage](t, response) {
			switch string(event["type"]) {
			case `"issue.closed"`, `"issue.reopened"`:
				closures = append(closures, event)
			}
		}
		return closures
	}
	readIssueClosures := func(t *testing.T) []map[string]json.RawMessage {
		t.Helper()
		return readClosures(t, apitest.DispatchRequest(t, handler, http.MethodGet, path+"/events", nil, "alice"))
	}
	before, closures := readIssue(t), readIssueClosures(t)
	if before.Status != "done" || before.ClosedAt == nil || before.Title != title || !slices.Equal(before.Labels, originalLabels) {
		t.Fatalf("issue after the close: status=%s closed_at=%v title=%q labels=%q", before.Status, before.ClosedAt, before.Title, before.Labels)
	}
	if len(closures) != 1 || string(closures[0]["type"]) != `"issue.closed"` {
		t.Fatalf("closure events after closing: got %d, want one issue.closed", len(closures))
	}
	assertIssue := func(t *testing.T, after model.Issue, labels []string) {
		t.Helper()
		if after.Key != before.Key || after.Status != "done" || after.ClosedAt == nil ||
			!after.ClosedAt.Equal(*before.ClosedAt) || after.Title != before.Title || !slices.Equal(after.Labels, labels) {
			t.Fatalf("issue %s: status=%s closed_at=%v title=%q labels=%q, want %s done at %v with title %q and labels %q",
				after.Key, after.Status, after.ClosedAt, after.Title, after.Labels, before.Key, before.ClosedAt, before.Title, labels)
		}
	}
	components := map[string]any{"mode": "none", "reason": "This issue does not change a component."}
	for _, tc := range []struct {
		name  string
		patch map[string]any
	}{
		{"add a label", map[string]any{"labels_add": []string{"new"}}},
		{"replace with an unrelated label", map[string]any{"labels": []string{"new"}}},
		{"remove a label and edit the title", map[string]any{"labels": []string{"keep"}, "title": "Changed title"}},
		{"remove a label and reopen", map[string]any{"labels": []string{"keep"}, "status": "todo"}},
		{"remove a label and set components", map[string]any{"labels": []string{"keep"}, "components": components}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			apitest.AssertRefusedOnClosedIssue(t, tc.name, apitest.DispatchRequest(t, handler, http.MethodPatch, path, tc.patch, "alice"))
			after := readIssue(t)
			assertIssue(t, after, originalLabels)
			if after.LastSeq != before.LastSeq {
				t.Fatalf("last sequence after refused patch = %d, want %d", after.LastSeq, before.LastSeq)
			}
		})
	}

	remove := func(path string, labels []string) {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodPatch, path, map[string]any{"labels": labels}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("remove a label from the closed issue: status=%d body=%s, want 200", response.Code, response.Body.String())
		}
		assertIssue(t, apitest.DecodeBody[model.Issue](t, response), labels)
		assertIssue(t, readIssue(t), labels)
		if after := readIssueClosures(t); !reflect.DeepEqual(after, closures) {
			t.Fatalf("closure events changed after label removal: got %v, want %v", after, closures)
		}
	}
	remove(path, []string{"keep"})
	remove("/api/v2/issues/"+issue.Key, []string{})

	sidecar := apitest.DispatchRequest(t, handler, http.MethodPatch, path, map[string]any{"components": components}, "alice")
	apitest.RequireTaken(t, "set components alone on a closed issue", sidecar, http.StatusOK)
	if after := apitest.DecodeBody[model.Issue](t, sidecar); after.Components.Mode != "none" {
		t.Fatalf("closed issue components = %+v, want mode none", after.Components)
	}

	t.Run("remove a label after cancellation", func(t *testing.T) {
		rig := testserver.ChildStatusRig(t)
		parent := rig.Issue(t, []string{"legion"}, "", "in_progress")
		rig.PublishRoles(t, parent, testserver.ArchitectOf(apitest.ChildStatusArchitect))
		managing := rig.ProvenSession(t, apitest.ChildStatusArchitect)
		carrier := rig.Issue(t, nil, "", "in_progress")
		key := rig.Issue(t, originalLabels, parent, "testing")
		path := "/api/v2/issues/" + key
		v1Path := "/api/v1/issues/" + key
		const reason = "The receiving issue carries the remaining work."
		fold := map[string]any{
			"status": "done", "folded_into": carrier, "fold_reason": reason,
			"expected_sequence": apitest.IssueLastSeq(t, rig.Database, key),
		}
		apitest.RequireTaken(t, "cancel the child by folding it",
			managing.Send(t, http.MethodPatch, path, fold), http.StatusOK)

		readIssue := func() model.Issue {
			response := rig.AsPerson(t, http.MethodGet, v1Path, nil)
			apitest.RequireTaken(t, "read the folded issue", response, http.StatusOK)
			return apitest.DecodeBody[model.Issue](t, response)
		}
		type closeFacts struct {
			Disposition string `json:"disposition"`
			Reason      string `json:"reason"`
			FoldedInto  string `json:"folded_into"`
			Sequence    int64  `json:"close_sequence"`
		}
		readClose := func() closeFacts {
			response := rig.AsPerson(t, http.MethodGet, path+"/close", nil)
			apitest.RequireTaken(t, "read the cancelled close", response, http.StatusOK)
			return apitest.DecodeBody[closeFacts](t, response)
		}
		readFoldClosures := func() []map[string]json.RawMessage {
			return readClosures(t, rig.AsPerson(t, http.MethodGet, v1Path+"/events", nil))
		}
		before, closures := readIssue(), readFoldClosures()
		if before.Status != "done" || before.ClosedAt == nil || before.CancelledCloseSeq == 0 ||
			!slices.Equal(before.Labels, originalLabels) {
			t.Fatalf("issue after the fold: status=%s closed_at=%v cancelled_close_seq=%d labels=%q",
				before.Status, before.ClosedAt, before.CancelledCloseSeq, before.Labels)
		}
		if len(closures) != 1 || string(closures[0]["type"]) != `"issue.closed"` {
			t.Fatalf("fold history = %v, want one issue.closed", closures)
		}
		wantClose := closeFacts{
			Disposition: "cancelled", Reason: reason, FoldedInto: carrier, Sequence: before.CancelledCloseSeq,
		}
		assertFolded := func(labels []string) model.Issue {
			t.Helper()
			after := readIssue()
			if after.Status != before.Status || after.ClosedAt == nil || !after.ClosedAt.Equal(*before.ClosedAt) ||
				after.CancelledCloseSeq != before.CancelledCloseSeq || !slices.Equal(after.Labels, labels) {
				t.Fatalf("folded issue after label patch: status=%s closed_at=%v cancelled_close_seq=%d labels=%q",
					after.Status, after.ClosedAt, after.CancelledCloseSeq, after.Labels)
			}
			if got := readClose(); got != wantClose {
				t.Fatalf("close = %+v, want %+v", got, wantClose)
			}
			if got := readFoldClosures(); !reflect.DeepEqual(got, closures) {
				t.Fatalf("fold history = %v, want %v", got, closures)
			}
			return after
		}

		kept := []string{"keep"}
		fold["labels"] = kept
		fold["folded_into"] = rig.Issue(t, nil, "", "in_progress")
		fold["fold_reason"] = "Move the remaining work to another issue."
		fold["expected_sequence"] = before.LastSeq
		mixed := managing.Send(t, http.MethodPatch, path, fold)
		if mixed.Code != http.StatusBadRequest || !strings.Contains(mixed.Body.String(), `"code":"INVALID_ISSUE"`) {
			t.Fatalf("change the fold with a label removal: status=%d body=%s, want 400 INVALID_ISSUE",
				mixed.Code, mixed.Body.String())
		}
		if after := assertFolded(originalLabels); after.LastSeq != before.LastSeq {
			t.Fatalf("sequence after refused fold and label removal = %d, want %d", after.LastSeq, before.LastSeq)
		}

		removed := rig.AsPerson(t, http.MethodPatch, path, map[string]any{"labels": kept})
		apitest.RequireTaken(t, "remove a label from the folded Done issue", removed, http.StatusOK)
		assertFolded(kept)
	})
}

func TestClosedIssueRefusesLegionLabelRemovalByDaemon(t *testing.T) {
	t.Parallel()
	rig := testserver.NewLegionStatusRig(t)
	originalLabels := []string{"legion", "keep"}
	key := rig.Issue(t, originalLabels, "", "todo")
	path := "/api/v1/issues/" + key
	testserver.SetChildStatusAsPerson(t, rig, key, "done")
	readIssue := func() model.Issue {
		t.Helper()
		response := rig.AsPerson(t, http.MethodGet, path, nil)
		if response.Code != http.StatusOK {
			t.Fatalf("read the closed Legion issue: status=%d body=%s", response.Code, response.Body.String())
		}
		return apitest.DecodeBody[model.Issue](t, response)
	}
	before := readIssue()
	if before.Status != "done" || before.ClosedAt == nil || !slices.Equal(before.Labels, originalLabels) {
		t.Fatalf("Legion issue after the close: status=%s closed_at=%v labels=%q", before.Status, before.ClosedAt, before.Labels)
	}

	daemon := rig.Credential(t, apitest.LegionDaemonToken)
	refused := daemon.Send(t, http.MethodPatch, path, map[string]any{"labels": []string{"keep"}})
	if refused.Code != http.StatusForbidden {
		t.Fatalf("the daemon removes legion from a closed issue: status=%d body=%s, want 403", refused.Code, refused.Body.String())
	}
	refusal := apitest.DecodeBody[struct {
		Code string `json:"code"`
	}](t, refused)
	if refusal.Code != "LEGION_LABEL_NOT_PERMITTED" {
		t.Fatalf("the daemon's label refusal: got %q, want LEGION_LABEL_NOT_PERMITTED", refusal.Code)
	}
	after := readIssue()
	if after.Status != "done" || after.ClosedAt == nil || !after.ClosedAt.Equal(*before.ClosedAt) ||
		after.LastSeq != before.LastSeq || after.Title != before.Title || !slices.Equal(after.Labels, originalLabels) {
		t.Fatalf("Legion issue after the refused patch: status=%s closed_at=%v title=%q labels=%q last_seq=%d",
			after.Status, after.ClosedAt, after.Title, after.Labels, after.LastSeq)
	}
	allowed := daemon.Send(t, http.MethodPatch, path, map[string]any{"labels": []string{"legion"}})
	if allowed.Code != http.StatusOK {
		t.Fatalf("the same daemon removes an ordinary label: status=%d body=%s, want 200", allowed.Code, allowed.Body.String())
	}
	after = readIssue()
	if after.Status != "done" || after.ClosedAt == nil || !after.ClosedAt.Equal(*before.ClosedAt) || !slices.Equal(after.Labels, []string{"legion"}) {
		t.Fatalf("Legion issue after the allowed patch: status=%s closed_at=%v labels=%q", after.Status, after.ClosedAt, after.Labels)
	}
}
