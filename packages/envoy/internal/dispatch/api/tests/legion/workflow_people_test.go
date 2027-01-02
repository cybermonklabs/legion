//go:build testhooks

package legion_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/legion"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestWorkflowPeopleLeaveOutAPersonWhoOnlySnoozed(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	storetest.LetThreadRowsLackAPart(t, tour.Database)
	root := apitest.CreateThreadComment(t, tour.Handler, issue.Key, map[string]any{"body": "Which canary gets it?"}, "alice").ID
	apitest.SeedPeople(t, tour.Database, apitest.MentionBob)
	storetest.PlantSnoozeAlone(t, tour.Database, apitest.MentionBob, "comment", root)
	session := testserver.PeopleSession(t, tour, issue, apitest.TourSession)
	requireOwed := func(body string, want map[string]bool) {
		t.Helper()
		apitest.WantStatus(t, "the session's reply", testserver.PeopleRequest(t, tour, http.MethodPost, "/api/v2/issues/"+issue.Key+"/comments", session, map[string]any{
			"body": body, "reply_to": root, "actor": map[string]string{"kind": "session", "id": apitest.TourSession},
		}), http.StatusCreated)
		for login, owed := range want {
			got := false
			for _, notice := range testserver.ReadPeopleSnapshot(t, tour, issue, testserver.TourPerson(login)).People.Notices {
				got = got || notice.ID == root && notice.Recipient == "user:"+login
			}
			if got != owed {
				t.Errorf("the reply %q is owed to %s: %t, want %t", body, login, got, owed)
			}
		}
	}
	requireOwed("The first one.", map[string]bool{"alice": true, apitest.MentionBob: false})
	requireOwed("The second one, "+apitest.BobLink+".", map[string]bool{"alice": true, apitest.MentionBob: true})
}

func TestWorkflowPeopleKeepsAnsweredWaitWhileAnotherAskOpens(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	asker := testserver.PeopleSession(t, tour, issue, apitest.TourSession)
	person := testserver.TourPerson("alice")
	contract := testserver.NewTourContract(t)
	askRoute, stateRoute := tour.RequireMounted(t, http.MethodPost, "/issues/{key}/asks"), tour.RequireMounted(t, http.MethodPut, "/asks/{id}/state")
	workflowRoute := tour.RequireMounted(t, http.MethodGet, "/issues/{key}/workflow")
	waitRoute := tour.RequireMounted(t, http.MethodPut, "/issues/{key}/workflow/waits/{id}")
	ackRoute := tour.RequireMounted(t, http.MethodPut, "/issues/{key}/workflow/waits/{id}/acknowledgement")
	open := func(question string) string {
		resp := apitest.WantStatus(t, "open question", testserver.PeopleRequest(t, tour, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", asker, map[string]any{
			"question": question, "actor": map[string]string{"kind": "session", "id": apitest.TourSession},
		}), http.StatusCreated)
		contract.Hold(t, askRoute, resp)
		row := apitest.DecodeBody[displaymodel.AskCreatedV2](t, resp)
		if row.ID == "" {
			t.Fatalf("question response has no ID: %s", resp.Body.String())
		}
		return row.ID
	}
	readWorkflow := func(caller testserver.TourCaller) legion.IssueWorkflowReadForTest {
		t.Helper()
		resp := apitest.WantStatus(t, "read the issue's workflow", testserver.PeopleRequest(t, tour, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", caller, nil), http.StatusOK)
		contract.Hold(t, workflowRoute, resp)
		return apitest.DecodeBody[legion.IssueWorkflowReadForTest](t, resp)
	}
	first := open("Which branch ships?")
	answerPath := "/api/v2/asks/" + first + "/state"
	answer := map[string]any{"state": "answered", "text": "The release branch.", "expected_edited_at": nil}
	contract.Hold(t, stateRoute, apitest.WantStatus(t, "answer first question", testserver.PeopleRequest(t, tour, http.MethodPut, answerPath, person, answer), http.StatusOK))
	opened := testserver.PeopleAskEvent(t, tour, issue.Key, first, "ask.opened")
	answered := testserver.PeopleAskEvent(t, tour, issue.Key, first, "ask.answered")
	second := open("Which canary gets it?")
	contract.Hold(t, stateRoute, apitest.WantStatus(t, "read back a late repeat of the first answer", testserver.PeopleRequest(t, tour, http.MethodPut, answerPath, person, answer), http.StatusOK))
	var repeatedEvents int
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select count(*) from events where issue_key = $1 and type = 'ask.answered' and payload->>'id' = $2
	`, issue.Key, first).Scan(&repeatedEvents); err != nil || repeatedEvents != 1 {
		t.Fatalf("the repeated answer left %d answer events, want one: %v", repeatedEvents, err)
	}
	people := readWorkflow(person).People
	if len(people.Asks) != 2 || people.Notices == nil {
		t.Fatalf("got %d asks and notices %v, want both asks and an available notice result", len(people.Asks), people.Notices)
	}
	old, next := people.Asks[0], people.Asks[1]
	if old.ID != first {
		old, next = next, old
	}
	if old.ID != first {
		t.Fatalf("snapshot dropped answered ask %s: %+v", first, people.Asks)
	}
	if old.Link != "dispatch://"+issue.Key+"/ask/"+first || old.Kind != "question" || old.State != "answered" || old.Author.Kind != "session" || old.Author.ID != apitest.TourSession || old.Opened == nil || old.Opened.ID != opened.ID || old.Opened.Seq != opened.Seq {
		t.Errorf("first question = %+v, opened by %s at %+v", old, apitest.TourSession, opened)
	}
	if old.Answered == nil || old.Answered.ID != answered.ID || old.Answered.Seq != answered.Seq || !old.Answered.At.Equal(answered.At) || old.Answered.Actor.Kind != "user" || old.Answered.Actor.ID != "alice" || old.Answer == nil || old.Answer.Text == nil || *old.Answer.Text != "The release branch." {
		t.Errorf("first answer = %+v source %+v, want the answer by alice at %+v", old.Answer, old.Answered, answered)
	}
	if next.ID != second || next.State != "open" || next.Answer != nil || next.Answered != nil || next.Opened == nil || next.Opened.Seq <= answered.Seq {
		t.Errorf("second ask = %+v, want an open question after the first answer at %d", next, answered.Seq)
	}
	daemon := testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As
	apitest.WantStatus(t, "publish the proven architect of the issue", testserver.PeopleRequest(t, tour, http.MethodPut,
		"/api/v2/issues/"+issue.Key+"/role-holder-session-set", daemon, map[string]any{
			"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: apitest.TourSession}},
			"actor":   map[string]string{"kind": "session", "id": core.LegionDaemonSessionOfForTest(issue.Key)},
		}), http.StatusOK)
	register := func(id, ask string, revision int, caller testserver.TourCaller) *httptest.ResponseRecorder {
		t.Helper()
		resp := testserver.PeopleRequest(t, tour, http.MethodPut, "/api/v2/issues/"+issue.Key+"/workflow/waits/"+id, caller,
			map[string]any{"ask_id": ask, "ask_revision": revision})
		contract.HoldStatusOrDefault(t, waitRoute, resp)
		return resp
	}
	firstWait, nextWait := uuid.NewString(), uuid.NewString()
	apitest.WantStatus(t, "refuse to declare a wait without the architect's credential", register(firstWait, first, old.Revision, person), http.StatusForbidden)
	firstReceipt := apitest.DecodeBody[workflowstore.WorkflowWait](t, apitest.WantStatus(t, "declare the already-answered wait", register(firstWait, first, old.Revision, asker), http.StatusOK))
	if firstReceipt.ID != firstWait || firstReceipt.AskID != first || firstReceipt.AskRevision != old.Revision || firstReceipt.Link != old.Link || firstReceipt.Answered == nil || firstReceipt.Answered.Seq != answered.Seq {
		t.Fatalf("wait declared after its answer = %+v, want exact wait and answer at %d", firstReceipt, answered.Seq)
	}
	apitest.WantStatus(t, "declare the newer wait", register(nextWait, second, next.Revision, asker), http.StatusOK)
	apitest.WantStatus(t, "repeat the original declaration", register(firstWait, first, old.Revision, asker), http.StatusOK)
	apitest.WantStatus(t, "refuse altered provenance on a repeat", register(firstWait, second, next.Revision, asker), http.StatusConflict)
	waits := readWorkflow(person).People.Waits
	hasFirst, hasNext := false, false
	for _, wait := range waits {
		hasFirst = hasFirst || wait.ID == firstWait && wait.Current && wait.Answered != nil && wait.Answered.ID == answered.ID
		hasNext = hasNext || wait.ID == nextWait && wait.Current && wait.AskID == second && wait.Answered == nil
	}
	if !hasFirst || !hasNext {
		t.Fatalf("waits = %+v, want the exact first resolution and unanswered newer wait", waits)
	}
	notices := readWorkflow(asker).People.Notices
	if len(notices) != 1 || notices[0].ID != firstWait || notices[0].SourceID != first || notices[0].Recipient != "role:architect" {
		t.Fatalf("architect notices = %+v, want the answered wait %s", notices, firstWait)
	}
	ack := func(id string, event int64, caller testserver.TourCaller) *httptest.ResponseRecorder {
		t.Helper()
		resp := testserver.PeopleRequest(t, tour, http.MethodPut, "/api/v2/issues/"+issue.Key+"/workflow/waits/"+id+"/acknowledgement",
			caller, map[string]any{"answer_event_id": event, "disposition": "received"})
		contract.HoldStatusOrDefault(t, ackRoute, resp)
		return resp
	}
	apitest.WantStatus(t, "refuse answer event from an unrelated wait", ack(nextWait, answered.ID, asker), http.StatusConflict)
	apitest.WantStatus(t, "refuse acknowledgement by a reader other than the architect", ack(firstWait, answered.ID, person), http.StatusForbidden)
	receipt := apitest.DecodeBody[workflowstore.WorkflowWait](t, apitest.WantStatus(t, "acknowledge exact wait answer", ack(firstWait, answered.ID, asker), http.StatusOK))
	repeated := apitest.DecodeBody[workflowstore.WorkflowWait](t, apitest.WantStatus(t, "recover exact wait acknowledgement", ack(firstWait, answered.ID, asker), http.StatusOK))
	if receipt.Acknowledged == nil || repeated.Acknowledged == nil || receipt.Acknowledged.ID != repeated.Acknowledged.ID || receipt.Disposition != "received" {
		t.Fatalf("acknowledgement and repeat = %+v and %+v", receipt, repeated)
	}
	requireWaitPayloads(t, tour, issue.Key, firstWait,
		map[string]any{"wait_id": firstWait, "ask_id": first, "ask_revision": old.Revision},
		map[string]any{"wait_id": firstWait, "disposition": "received", "answer_event_id": answered.ID})
	if got := readWorkflow(asker).People.Notices; got == nil || len(got) != 0 {
		t.Fatalf("acknowledged wait still appears in notices: %+v", got)
	}
}

func TestADeclaredWaitNamesThePersonWhoIsAskedAmongItsRecipients(t *testing.T) {
	t.Parallel()
	f := testserver.NewPeopleReviewFixture(t)
	api.ServerDepsForTest(f.Tour.Served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: f.Tour.Database}, ids)
	}
	contract := testserver.NewTourContract(t)
	asked := apitest.WantStatus(t, "open an ask of a person", testserver.PeopleRequest(t, f.Tour, http.MethodPost,
		f.Path+"/asks", f.Architect, map[string]string{"question": "Which branch should ship?", "asked_of": "alice"}), http.StatusCreated)
	contract.Hold(t, f.Tour.RequireMounted(t, http.MethodPost, "/issues/{key}/asks"), asked)
	ask := apitest.DecodeBody[displaymodel.AskCreatedV2](t, asked)
	declared := apitest.WantStatus(t, "declare a wait on the open ask", f.Declaration(t, ask.Ask, uuid.NewString(), nil), http.StatusOK)
	contract.Hold(t, f.Tour.RequireMounted(t, http.MethodPut, "/issues/{key}/workflow/waits/{id}"), declared)
	answer := apitest.DecodeBody[struct {
		workflowstore.WorkflowWait
		Recipients *model.WriteRecipients `json:"write_recipients"`
	}](t, declared)
	if answer.AskID != ask.ID || answer.Recipients == nil || !answer.Recipients.Known || !slices.ContainsFunc(answer.Recipients.Items, func(item model.WriteRecipient) bool {
		return item.Kind == "person" && item.ID == "alice" && item.State == "inbox"
	}) {
		t.Fatalf("the declared wait on ask %s = %+v with write_recipients %+v, want a known audience with alice, who holds the ask in the Inbox", ask.ID, answer.WorkflowWait, answer.Recipients)
	}
}

func requireWaitPayloads(t *testing.T, tour *testserver.RouteTour, issue, wait string, declared, acknowledged map[string]any) {
	t.Helper()
	for kind, want := range map[string]map[string]any{"workflow.wait.declared": declared, "workflow.wait.acknowledged": acknowledged} {
		var stored string
		var whole bool
		if err := tour.Database.Pool.QueryRow(t.Context(), `
			select payload::text, payload = $4::jsonb from events where issue_key = $1 and type = $2 and payload->>'wait_id' = $3
		`, issue, kind, wait, want).Scan(&stored, &whole); err != nil || !whole {
			t.Errorf("%s stored %s (%v), want exactly %v", kind, stored, err, want)
		}
	}
}

func TestWorkflowPeopleKeepsAnOwedNoticeAcrossAnUnrelatedAck(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	first := tour.TargetedMessage(t, issue)
	second := tour.TargetedMessage(t, issue)
	recipient := testserver.PeopleSession(t, tour, issue, apitest.TourRecipient)
	other := testserver.PeopleSession(t, tour, issue, apitest.TourSession)
	reply := func(message, session string, caller testserver.TourCaller) *httptest.ResponseRecorder {
		return testserver.PeopleRequest(t, tour, http.MethodPost, "/api/v2/messages/"+message+"/replies", caller, map[string]any{
			"attempt": 1, "body": "Got it.", "actor": map[string]string{"kind": "session", "id": session},
		})
	}
	wrong := reply(second, apitest.TourSession, other)
	apitest.WantStatus(t, "refuse right notice from wrong recipient", wrong, http.StatusForbidden)
	apitest.WantStatus(t, "acknowledge only the first notice", reply(first, apitest.TourRecipient, recipient), http.StatusCreated)
	apitest.WantStatus(t, "repeat an acknowledgement", reply(first, apitest.TourRecipient, recipient), http.StatusOK)
	got := testserver.ReadPeopleSnapshot(t, tour, issue, recipient).People.Notices
	if len(got) != 1 || got[0].ID != second || got[0].Recipient != "session:"+apitest.TourRecipient || got[0].Attempt != 1 {
		t.Fatalf("recipient sees %+v, want only the second notice %s attempt 1", got, second)
	}
	if got := testserver.ReadPeopleSnapshot(t, tour, issue, other).People.Notices; got == nil || len(got) != 0 {
		t.Errorf("unrelated reader sees %+v, want an available empty result", got)
	}
	apitest.WantStatus(t, "acknowledge the second notice", reply(second, apitest.TourRecipient, recipient), http.StatusCreated)
	if got := testserver.ReadPeopleSnapshot(t, tour, issue, recipient).People.Notices; got == nil || len(got) != 0 {
		t.Errorf("after the matching reply, notices = %+v, want an available empty result", got)
	}
	person := testserver.TourPerson("alice")
	personIssue := tour.Issue(t)
	const replySession = "session-people-inbox"
	replier := testserver.PeopleSession(t, tour, personIssue, replySession)
	messagePath := "/api/v2/issues/" + personIssue.Key + "/messages"
	root := apitest.DecodeBody[model.Message](t, apitest.WantStatus(t, "post a person's issue message", testserver.PeopleRequest(t, tour,
		http.MethodPost, messagePath, person, map[string]string{"body": "What did the canary show?"}), http.StatusCreated))
	postReply := func(text string) model.Message {
		t.Helper()
		return apitest.DecodeBody[model.Message](t, apitest.WantStatus(t, "post an agent reply for the person", testserver.PeopleRequest(t, tour,
			http.MethodPost, messagePath, replier, map[string]any{"body": text, "in_reply_to": root.ID,
				"actor": map[string]string{"kind": "session", "id": replySession}}), http.StatusCreated))
	}
	before := postReply("The canary passed.")
	after := postReply("The rollout passed too.")
	mark := func(through time.Time) {
		t.Helper()
		apitest.WantStatus(t, "record exactly which person notice was read", testserver.PeopleRequest(t, tour, http.MethodPatch,
			"/api/v2/me/marks/thread/"+root.ID, person, map[string]string{"read_through": through.Format(time.RFC3339Nano)}), http.StatusOK)
	}
	mark(before.CreatedAt)
	forPerson := testserver.ReadPeopleSnapshot(t, tour, personIssue, person).People.Notices
	if len(forPerson) != 1 || forPerson[0].ID != root.ID || forPerson[0].SourceID != after.ID || forPerson[0].Recipient != "user:alice" {
		t.Fatalf("old read mark left %+v, want alice's newer notice %s", forPerson, after.ID)
	}
	if forAgent := testserver.ReadPeopleSnapshot(t, tour, personIssue, replier).People.Notices; len(forAgent) != 0 {
		t.Fatalf("an agent received the person's unread thread: %+v", forAgent)
	}
	mark(after.CreatedAt)
	if forPerson = testserver.ReadPeopleSnapshot(t, tour, personIssue, person).People.Notices; forPerson == nil || len(forPerson) != 0 {
		t.Fatalf("read-through the actual notice left %+v", forPerson)
	}
}

func TestWorkflowPeopleWritesOnlyHoldTheirOwnIssue(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	a := tour.Issue(t)
	person := testserver.TourPerson("alice")
	b := apitest.DecodeBody[apitest.TourIssue](t, apitest.WantStatus(t, "create B in A's project", testserver.PeopleRequest(t, tour, http.MethodPost,
		"/api/v1/issues", person, map[string]string{"project": core.LegionProjectOfForTest(a.Key), "title": "Independent issue"}), http.StatusCreated))
	pending, err := tour.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer pending.Rollback(t.Context())
	if err := store.LockOwner(t.Context(), pending, store.IssueOwner(a.Key)); err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	writeA := tour.Request(t, *core.NewApiRouteForTest(core.ApiRouteFieldsForTest{RouteRow: core.RouteRowForTest{Method: http.MethodPost, Pattern: "/api/v2/issues/" + a.Key + "/asks"}}),
		testserver.TourRequest{As: person, Body: map[string]string{"question": "Is A ready?"}}, "")
	go func() { done <- tour.Serve(writeA) }()
	storetest.WaitForLockWaiters(t, pending, 1)
	ask := testserver.PeopleRequest(t, tour, http.MethodPost, "/api/v2/issues/"+b.Key+"/asks", person, map[string]string{"question": "Is B ready?"})
	apitest.WantStatus(t, "B's question while A is held", ask, http.StatusCreated)
	message := tour.TargetedMessage(t, b)
	select {
	case early := <-done:
		t.Fatalf("A's question escaped its owner lock: %d %s", early.Code, early.Body.String())
	default:
	}
	if err := pending.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	apitest.WantStatus(t, "A's question after releasing its lock", testwait.Receive(t, "A's write after unlocking", done), http.StatusCreated)
	recipient := testserver.PeopleSession(t, tour, b, apitest.TourRecipient)
	people := testserver.ReadPeopleSnapshot(t, tour, b, recipient).People
	if len(people.Asks) != 1 || len(people.Notices) != 1 || people.Notices[0].ID != message {
		t.Fatalf("B's committed facts = %+v, want its question and its message %s", people, message)
	}
}

func TestWorkflowPeopleKeepsApprovalAndStatusAtTheirStandingRevisions(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	person := testserver.TourPerson("alice")
	ask := apitest.RequestApproval(t, tour.Handler, issue.Document)
	review := apitest.ReviewDocument(t, tour.Handler, issue.Document, "alice", "approved", "")
	if ask.ID == "" || review.ID == "" || review.Version != 1 {
		t.Fatalf("approval request/review = %+v / %+v", ask, review)
	}
	issuePath := "/api/v1/issues/" + issue.Key
	apitest.WantStatus(t, "park issue after approval", testserver.PeopleRequest(t, tour, http.MethodPatch, issuePath, person, map[string]string{"status": "backlog"}), http.StatusOK)
	var statusSeq int
	if err := tour.Database.Pool.QueryRow(t.Context(), `
		select seq from events where issue_key = $1 and type = 'issue.updated' and payload->'changed' @> '["status"]'
		order by seq desc limit 1
	`, issue.Key).Scan(&statusSeq); err != nil || statusSeq <= 0 {
		t.Fatalf("read the real status change: seq=%d error=%v", statusSeq, err)
	}
	apitest.WantStatus(t, "retitle without moving status", testserver.PeopleRequest(t, tour, http.MethodPatch, issuePath, person, map[string]string{"title": "Another title"}), http.StatusOK)
	people := testserver.ReadPeopleSnapshot(t, tour, issue, person).People
	if people.Status.Value != "backlog" || people.Status.Changed == nil || people.Status.Changed.Seq != statusSeq || people.Status.Changed.Actor.ID != "alice" {
		t.Errorf("standing status = %+v, want backlog from alice at sequence %d", people.Status, statusSeq)
	}
	if len(people.Approvals) != 1 || people.Approvals[0].Artifact != issue.Document || people.Approvals[0].Review == nil || people.Approvals[0].Review.ID != review.ID || people.Approvals[0].Review.Version != 1 || people.Approvals[0].Review.State != "approved" {
		t.Errorf("standing approvals = %+v, want review %s on version 1 of %s", people.Approvals, review.ID, issue.Document)
	}
	missing := testserver.PeopleRequest(t, tour, http.MethodGet, "/api/v2/issues/"+core.LegionProjectOfForTest(issue.Key)+"-99999/workflow", person, nil)
	apitest.WantStatus(t, "an unavailable issue has no empty workflow snapshot", missing, http.StatusNotFound)
}

func TestWorkflowPeopleDoesNotDropAnAnswerToAnEarlierDeclaredWait(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	issue := tour.Issue(t)
	architect := testserver.PeopleSession(t, tour, issue, apitest.TourSession)
	person := testserver.TourPerson("alice")
	daemon := testserver.OutageByItsDaemon(t, tour, core.LegionProjectOfForTest(issue.Key), nil).As
	issuePath := "/api/v2/issues/" + issue.Key
	apitest.WantStatus(t, "publish the architect", testserver.PeopleRequest(t, tour, http.MethodPut, issuePath+"/role-holder-session-set", daemon, map[string]any{
		"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: apitest.TourSession}},
		"actor":   map[string]string{"kind": "session", "id": core.LegionDaemonSessionOfForTest(issue.Key)},
	}), http.StatusOK)

	declare := func(question string) (string, string) {
		t.Helper()
		opened := testserver.PeopleRequest(t, tour, http.MethodPost, issuePath+"/asks", architect, map[string]any{
			"question": question,
			"actor":    map[string]string{"kind": "session", "id": apitest.TourSession},
		})
		ask := apitest.DecodeBody[model.Ask](t, apitest.WantStatus(t, "open question", opened, http.StatusCreated))
		source := testserver.PeopleAskEvent(t, tour, issue.Key, ask.ID, "ask.opened")
		wait := uuid.NewString()
		apitest.WantStatus(t, "declare wait before its answer", testserver.PeopleRequest(t, tour, http.MethodPut, issuePath+"/workflow/waits/"+wait, architect,
			map[string]any{"ask_id": ask.ID, "ask_revision": source.Seq}), http.StatusOK)
		return ask.ID, wait
	}
	firstAsk, firstWait := declare("Which release branch should ship?")
	secondAsk, secondWait := declare("Which canary should receive it?")
	apitest.WantStatus(t, "answer the first of the two waiting questions", testserver.PeopleRequest(t, tour, http.MethodPut,
		"/api/v2/asks/"+firstAsk+"/state", person, map[string]any{
			"state": "answered", "text": "The release branch.", "expected_edited_at": nil,
		}), http.StatusOK)
	answer := testserver.PeopleAskEvent(t, tour, issue.Key, firstAsk, "ask.answered")
	snapshot := testserver.ReadPeopleSnapshot(t, tour, issue, architect).People
	if !slices.ContainsFunc(snapshot.Waits, func(wait apitest.PeopleTestWait) bool {
		return wait.ID == firstWait && wait.AskID == firstAsk && wait.Answer != nil && wait.Answer.ID == answer.ID
	}) {
		t.Fatalf("the first wait lost its answer when the second wait was declared: waits=%+v, answer=%+v", snapshot.Waits, answer)
	}
	if !slices.ContainsFunc(snapshot.Waits, func(wait apitest.PeopleTestWait) bool {
		return wait.ID == secondWait && wait.AskID == secondAsk && wait.Answer == nil
	}) {
		t.Fatalf("the second wait did not remain unanswered: %+v", snapshot.Waits)
	}
	if len(snapshot.Notices) != 1 || snapshot.Notices[0].ID != firstWait || snapshot.Notices[0].SourceID != firstAsk {
		t.Fatalf("the architect is owed the first wait's answer: %+v", snapshot.Notices)
	}
}

func TestWorkflowWaitRequiresADaemonProvenArchitect(t *testing.T) {
	t.Parallel()
	f := testserver.NewPeopleReviewFixture(t)
	answered, wait := f.Wait(t)
	f.Answer(t, answered, f.Person, "Ship the release branch.", nil)
	answer := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, answered.ID, "ask.answered")
	newAsk := f.Open(t)
	revision := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, newAsk.ID, "ask.opened").Seq
	legacySession := "ses_legacy_wait_holder"
	legacy := testserver.PeopleSession(t, f.Tour, f.Issue, legacySession)
	rolePath := f.Path + "/role-holder-session-set"
	publication := map[string]any{
		"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: legacySession}},
		"actor":   apitest.DaemonSessionOf(core.LegionProjectOfForTest(f.Issue.Key)),
	}
	apitest.WantStatus(t, "publish the legacy holder", apitest.BearerRequest(t, f.Tour.Handler, http.MethodPut, rolePath, publication), http.StatusOK)
	var proven, requiresProof bool
	err := f.Tour.Database.Pool.QueryRow(t.Context(), `
		select h.daemon_proven, p.proven_sessions
		from issue_role_session_holders h join issues i on i.key = h.issue_key
		join projects p on p.key = i.project_key
		where h.issue_key = $1 and h.role = 'architect' and h.session = $2
	`, f.Issue.Key, legacySession).Scan(&proven, &requiresProof)
	if err != nil || proven || requiresProof {
		t.Fatalf("need a legacy-only holder in a project admitting legacy publications: proof=%t policy=%t error=%v", proven, requiresProof, err)
	}

	notices := testserver.ReadPeopleSnapshot(t, f.Tour, f.Issue, legacy).People.Notices
	if len(notices) != 0 {
		t.Errorf("the legacy holder received wait notices: %+v", notices)
	}
	newWaitPath := f.Path + "/workflow/waits/" + uuid.NewString()
	declare := map[string]any{"ask_id": newAsk.ID, "ask_revision": revision}
	ackPath := f.Path + "/workflow/waits/" + wait + "/acknowledgement"
	ack := map[string]any{"answer_event_id": answer.ID, "disposition": "received"}
	for operation, reply := range map[string]*httptest.ResponseRecorder{
		"declare": testserver.PeopleRequest(t, f.Tour, http.MethodPut, newWaitPath, legacy, declare),
		"ack":     testserver.PeopleRequest(t, f.Tour, http.MethodPut, ackPath, legacy, ack),
	} {
		if reply.Code != http.StatusForbidden {
			t.Errorf("the legacy holder could %s: status=%d body=%s", operation, reply.Code, reply.Body)
		} else if code, _ := testserver.RefusalOf(t, reply); code != "ROLE_HOLDER_FORBIDDEN" {
			t.Errorf("the legacy holder's %s returned %s, want ROLE_HOLDER_FORBIDDEN", operation, code)
		}
	}
	if t.Failed() {
		return
	}

	apitest.WantStatus(t, "republish the same session under daemon proof",
		testserver.PeopleRequest(t, f.Tour, http.MethodPut, rolePath, f.Daemon, publication), http.StatusOK)
	f.Architect = legacy
	f.RequireOwed(t, wait, answer)
	wrongKey := legacy
	wrongKey.Broker = testserver.NewBrokerCaller(t)
	for _, attempt := range []struct {
		path string
		body map[string]any
	}{
		{newWaitPath, declare},
		{ackPath, ack},
	} {
		response := apitest.WantStatus(t, "refuse the architect token under a different proof key",
			testserver.PeopleRequest(t, f.Tour, http.MethodPut, attempt.path, wrongKey, attempt.body), http.StatusUnauthorized)
		if code, _ := testserver.RefusalOf(t, response); code != "BROKER_TOKEN_KEY_MISMATCH" {
			t.Fatalf("%s returned %s, want BROKER_TOKEN_KEY_MISMATCH", attempt.path, code)
		}
	}
	apitest.WantStatus(t, "declare with daemon proof", testserver.PeopleRequest(t, f.Tour, http.MethodPut, newWaitPath, legacy, declare), http.StatusOK)
	apitest.WantStatus(t, "acknowledge with daemon proof", testserver.PeopleRequest(t, f.Tour, http.MethodPut, ackPath, legacy, ack), http.StatusOK)
}

func TestATaskWaitOfAnUnknownAttemptOrWaitIsRefusedAsItsRowDeclares(t *testing.T) {
	t.Parallel()
	rig := testserver.NewTaskSettlementFixture(t, map[string]any{"id": "work", "role": "implementer"})
	attempt := rig.Take(t, "work", rig.Team)
	worker := rig.Worker(t, "session-waiting-worker")
	proof := report.TaskWaitProof{
		Task: apitest.TaskAttemptIn(t, rig.Workflow(t), attempt).TaskKey, Attempt: attempt, Launch: 1, Session: worker.Token,
		TeamRun: rig.Team, BindingID: rig.Confirm(t, attempt, rig.Team, worker),
	}
	unknown := proof
	unknown.Attempt = uuid.NewString()
	path := "/workflow/waits/" + uuid.NewString()
	declare := func(proof report.TaskWaitProof) *httptest.ResponseRecorder {
		return rig.Call(t, http.MethodPut, path, rig.Daemon, map[string]any{"task_wait": report.TaskWaitDeclaration{
			TaskWaitProof: proof, WaitingOn: "The review of the change", WakeAt: time.Now().Add(time.Hour),
		}})
	}
	acknowledge := func() *httptest.ResponseRecorder {
		return rig.Call(t, http.MethodPut, path+"/acknowledgement", rig.Daemon, map[string]any{"task_wait": proof})
	}
	apitest.RequireRefused(t, declare(unknown), http.StatusNotFound, "RUN_REPORT_NOT_FOUND")
	apitest.RequireRefused(t, acknowledge(), http.StatusNotFound, "RUN_REPORT_NOT_FOUND")
	apitest.WantStatus(t, "declare the wait of the held attempt", declare(proof), http.StatusOK)
	apitest.WantStatus(t, "end the declared wait", acknowledge(), http.StatusOK)
}

func TestWorkflowPeopleHandOnPreservesDeclaredWait(t *testing.T) {
	t.Parallel()
	f := testserver.NewPeopleReviewFixture(t)
	ask, wait := f.Wait(t)
	apitest.HandAskOn(t, f.Tour.Handler, ask.ID, "bob", "alice")
	got := testserver.ReadPeopleSnapshot(t, f.Tour, f.Issue, f.Architect).People
	if len(got.Waits) != 1 || !got.Waits[0].Current {
		t.Errorf("handing the same wording to Bob ended the current wait: %+v", got.Waits)
	}
	f.Answer(t, ask, testserver.TourPerson("bob"), "The release branch.", nil)
	answer := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.answered")
	if answer.Actor.ID != "bob" {
		t.Fatalf("writer = %+v, want Bob", answer.Actor)
	}
	f.RequireOwed(t, wait, answer)
}

func TestWorkflowPeoplePersonActionResolvesWait(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"resolved", "retracted", "comment"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewPeopleReviewFixture(t)
			ask, wait := f.Wait(t)
			var source apitest.PeopleTestSource
			if action == "comment" {
				posted := apitest.DecodeBody[model.Comment](t, apitest.WantStatus(t, "reply in the ask thread",
					testserver.PeopleRequest(t, f.Tour, http.MethodPost, f.Path+"/comments", f.Person, map[string]string{
						"ask_id": ask.ID, "body": "Please list the candidate branches.",
					}), http.StatusCreated))
				source = testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, posted.ID, "comment.created")
			} else {
				apitest.WantStatus(t, "close the ask as a person", testserver.PeopleRequest(t, f.Tour, http.MethodPut,
					"/api/v2/asks/"+ask.ID+"/state", f.Person, map[string]string{
						"state": action, "reason": "Settled in the call.",
					}), http.StatusOK)
				source = testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.resolved")
			}
			if source.Actor.Kind != "user" || source.Actor.ID != "alice" {
				t.Fatalf("person action writer = %+v", source.Actor)
			}
			f.RequireOwed(t, wait, source)
		})
	}
}

func TestWorkflowPeopleAnswerReplacementOwesTheCurrentEvent(t *testing.T) {
	t.Parallel()
	f := testserver.NewPeopleReviewFixture(t)
	ask, wait := f.Wait(t)
	first := f.Answer(t, ask, f.Person, "Use the release branch.", nil)
	firstEvent := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.answered")
	ack := func(source apitest.PeopleTestSource) *httptest.ResponseRecorder {
		t.Helper()
		return testserver.PeopleRequest(t, f.Tour, http.MethodPut, f.Path+"/workflow/waits/"+wait+"/acknowledgement", f.Architect,
			map[string]any{"answer_event_id": source.ID, "disposition": "received"})
	}
	apitest.WantStatus(t, "acknowledge the original answer", ack(firstEvent), http.StatusOK)
	f.Answer(t, ask, f.Person, "Use main.", &first.Answer.At)
	var latest apitest.PeopleTestSource
	if err := f.Tour.Database.Pool.QueryRow(t.Context(), `
		select id, seq, created_at, actor from events
		where issue_key = $1 and type = 'ask.answered' and payload->>'id' = $2 and seq > $3
	`, f.Issue.Key, ask.ID, firstEvent.Seq).Scan(&latest.ID, &latest.Seq, &latest.At, &latest.Actor); err != nil {
		t.Fatalf("read the replacement answer event: %v", err)
	}
	f.RequireOwed(t, wait, latest)
	apitest.WantStatus(t, "refuse an old acknowledgement after replacement", ack(firstEvent), http.StatusConflict)
	apitest.WantStatus(t, "acknowledge the replacement answer", ack(latest), http.StatusOK)
	if got := testserver.ReadPeopleSnapshot(t, f.Tour, f.Issue, f.Architect).People.Notices; len(got) != 0 {
		t.Fatalf("an exact acknowledgement left notices %+v", got)
	}
}

func TestWorkflowPeopleDeadlineWinsBeforeALateAnswer(t *testing.T) {
	t.Parallel()
	f := testserver.NewPeopleReviewFixture(t)
	contract, waitRoute := testserver.NewTourContract(t), f.Tour.RequireMounted(t, http.MethodPut, "/issues/{key}/workflow/waits/{id}")
	ackRoute := f.Tour.RequireMounted(t, http.MethodPut, "/issues/{key}/workflow/waits/{id}/acknowledgement")
	ask, wait := f.Open(t), uuid.NewString()
	deadline := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	input := map[string]any{"deadline": deadline}
	reply := apitest.WantStatus(t, "declare a due deadline", f.Declaration(t, ask, wait, input), http.StatusOK)
	contract.Hold(t, waitRoute, reply)
	saved := apitest.DecodeBody[workflowstore.WorkflowWait](t, reply)
	if saved.Deadline == nil || !saved.Deadline.Equal(deadline) || saved.Declared == nil {
		t.Fatalf("deadline receipt = %s, want %s and its declaration event", reply.Body, deadline)
	}
	contract.HoldStatusOrDefault(t, waitRoute, apitest.WantStatus(t, "reject a changed deadline on the same id", f.Declaration(t, ask, wait, nil), http.StatusConflict))
	answered := apitest.WantStatus(t, "answer the ask after its deadline", testserver.PeopleRequest(t, f.Tour, http.MethodPut,
		"/api/v2/asks/"+ask.ID+"/state", f.Person, map[string]any{"state": "answered", "text": "The release branch.", "expected_edited_at": nil}), http.StatusOK)
	contract.Hold(t, f.Tour.RequireMounted(t, http.MethodPut, "/asks/{id}/state"), answered)
	if answer := apitest.DecodeBody[displaymodel.AskWriteV2](t, answered); answer.ID != ask.ID || answer.State != "answered" {
		t.Fatalf("the late answer left ask %+v, want %s answered", answer, ask.ID)
	}
	late := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.answered")
	ack := func(body map[string]any) *httptest.ResponseRecorder {
		t.Helper()
		resp := testserver.PeopleRequest(t, f.Tour, http.MethodPut, f.Path+"/workflow/waits/"+wait+"/acknowledgement", f.Architect, body)
		contract.HoldStatusOrDefault(t, ackRoute, resp)
		return resp
	}
	apitest.WantStatus(t, "refuse a later answer", ack(map[string]any{"answer_event_id": late.ID, "disposition": "received"}), http.StatusConflict)
	apitest.WantStatus(t, "reject an unrelated declaration", ack(map[string]any{"deadline_event_id": late.ID, "disposition": "received"}), http.StatusConflict)
	receipt := map[string]any{"deadline_event_id": saved.Declared.ID, "disposition": "received"}
	first := apitest.DecodeBody[workflowstore.WorkflowWait](t, apitest.WantStatus(t, "receive the deadline", ack(receipt), http.StatusOK))
	again := apitest.DecodeBody[workflowstore.WorkflowWait](t, apitest.WantStatus(t, "repeat the deadline receipt", ack(receipt), http.StatusOK))
	if first.ID != wait || first.Answered != nil || first.Acknowledged == nil || again.Acknowledged == nil || first.Acknowledged.ID != again.Acknowledged.ID {
		t.Fatalf("deadline acknowledgement = %+v then %+v", first, again)
	}
	requireWaitPayloads(t, f.Tour, f.Issue.Key, wait,
		map[string]any{"wait_id": wait, "ask_id": ask.ID, "deadline": deadline,
			"ask_revision": testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.opened").Seq},
		map[string]any{"wait_id": wait, "disposition": "received", "deadline_event_id": saved.Declared.ID})
}

func TestWorkflowPeopleLeavesDeletedDocumentOutOfStandingApprovals(t *testing.T) {
	t.Parallel()
	f := testserver.NewPeopleReviewFixture(t)
	document := apitest.UploadDocument(t, f.Tour.Handler, "/api/v1/issues/"+f.Issue.Key, "notes.md", "# Notes\n\nA reviewable note.\n").Artifact
	apitest.RequestApproval(t, f.Tour.Handler, document.ID)
	apitest.ReviewDocument(t, f.Tour.Handler, document.ID, "alice", "approved", "")
	before := testserver.ReadPeopleSnapshot(t, f.Tour, f.Issue, f.Person).People.Approvals
	found := false
	for _, approval := range before {
		found = found || approval.Artifact == document.ID && approval.Review != nil
	}
	if !found {
		t.Fatalf("approval control didn't find %s: %+v", document.ID, before)
	}
	apitest.MarkDeleted(t, f.Tour.Database, document.ID, 1)
	for _, approval := range testserver.ReadPeopleSnapshot(t, f.Tour, f.Issue, f.Person).People.Approvals {
		if approval.Artifact == document.ID {
			t.Fatalf("deleted document %s is still a standing approval: %+v", document.ID, approval)
		}
	}
}

func TestWorkflowPeopleWaitEventsAreKnownToEventReads(t *testing.T) {
	t.Parallel()
	f := testserver.NewPeopleReviewFixture(t)
	ask, wait := f.Wait(t)
	f.Answer(t, ask, f.Person, "The release branch.", nil)
	source := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.answered")
	apitest.WantStatus(t, "acknowledge the answer", testserver.PeopleRequest(t, f.Tour, http.MethodPut,
		f.Path+"/workflow/waits/"+wait+"/acknowledgement", f.Architect,
		map[string]any{"answer_event_id": source.ID, "disposition": "received"}), http.StatusOK)
	events := "/api/v1/issues/" + f.Issue.Key + "/events"
	apitest.WantStatus(t, "exclude the two emitted wait events", testserver.PeopleRequest(t, f.Tour, http.MethodGet,
		events+"?exclude_types=workflow.wait.declared,workflow.wait.acknowledged", f.Person, nil), http.StatusOK)
}

func TestWorkflowPeopleLeavesListenerAuthorityOnTheDeliveryRoutes(t *testing.T) {
	t.Parallel()
	for _, route := range []string{"role", "successor"} {
		t.Run(route, func(t *testing.T) {
			t.Parallel()
			listener := apitest.NewRoleRouteListener(t)
			var authorityReads atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/v1/roles/") ||
					(strings.HasPrefix(r.URL.Path, "/v1/sessions/") && strings.HasSuffix(r.URL.Path, "/successors")) {
					authorityReads.Add(1)
				}
				listener.Serve(w, r)
			}))
			t.Cleanup(server.Close)
			brokered := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: server.URL, Relay: route == "successor"})
			issue := apitest.CreateInteractionIssue(t, brokered.Handler, apitest.BrokerTestProject, "Snapshot reply custody", "before")
			rig := &testserver.RoleRouteReplies{Listener: listener, Handler: brokered.Handler, Database: brokered.Database, Issue: issue.Key}
			const original, receiver, other = "ses_snapshot_original", "ses_snapshot_receiving", "ses_snapshot_other"
			target := "role:workflow-people-review"
			if route == "successor" {
				target = "session:" + original
			}
			message := apitest.CreateIssueMessage(t, rig.Handler, issue.Key, map[string]any{
				"body": "Which release carries the fix?", "delivery": "btw", "target": target,
			}, "alice")
			if route == "role" {
				if session, state, _ := rig.MessageAttempt(t, message); session != "" || state != "pending" {
					t.Fatalf("the role attempt = %q, %q, want unpinned and pending", session, state)
				}
				listener.Claim("workflow-people-review", receiver, true)
			} else {
				if got := testserver.SettledMessageDelivery(t, rig.Database, message.ID, 1); got.SessionID != original || got.State != "sent" {
					t.Fatalf("the direct attempt = %+v, want sent to %s", got, original)
				}
				listener.ReplaceAs(original, receiver, "named:"+apitest.BrokerTestProject+":"+apitest.BrokerTestPerson)
			}
			request := func(session, method, path string, body any) *httptest.ResponseRecorder {
				t.Helper()
				caller := testserver.NewBrokerCaller(t)
				token := "workflow-people-" + session + "-" + uuid.NewString()
				answer := apitest.LiveNamedToken(caller.Jkt)
				answer.Session = session
				brokered.Broker.Says(token, answer)
				return brokered.Serve(caller.Presenting(t, method, path, token, body))
			}
			path := "/api/v2/issues/" + issue.Key + "/workflow"
			before := authorityReads.Load()
			for _, who := range []string{other, receiver, original} {
				read := apitest.WantStatus(t, "read the workflow snapshot", request(who, http.MethodGet, path, nil), http.StatusOK)
				snapshot := apitest.DecodeBody[apitest.PeopleSnapshotRead](t, read)
				seen := false
				for _, notice := range snapshot.People.Notices {
					seen = seen || notice.ID == message.ID
				}
				want := route == "successor" && who == original
				if seen != want {
					t.Errorf("%s visible to %s = %t, want %t from the committed delivery attempt", message.ID, who, seen, want)
				}
			}
			if after := authorityReads.Load(); after != before {
				t.Errorf("snapshot performed %d listener authority reads, want zero", after-before)
			}
			reply := func(who string) *httptest.ResponseRecorder {
				t.Helper()
				return request(who, http.MethodPost, "/api/v2/messages/"+message.ID+"/replies", map[string]any{
					"actor": map[string]string{"kind": "session", "id": who}, "attempt": 1, "body": "The version is 4.",
				})
			}
			apitest.WantStatus(t, "refuse an unrelated delivery reply", reply(other), http.StatusForbidden)
			apitest.WantStatus(t, "the existing reply route accepts the rightful session", reply(receiver), http.StatusCreated)
			if after := authorityReads.Load(); after <= before {
				t.Error("the reply control made no listener authority read")
			}
		})
	}
}

func TestWorkflowPeopleUnpinnedIssueRoleNoticeFollowsProvedHolder(t *testing.T) {
	t.Parallel()
	f := testserver.NewPeopleReviewFixture(t)
	recipient := "role:" + legionkit.LegionRoleTokenOfForTest(f.Issue.Key, "architect")
	notice := apitest.CreateIssueMessage(t, f.Tour.Handler, f.Issue.Key, map[string]any{
		"body": "Please check the release candidate.", "target": recipient, "delivery": "btw",
	}, "alice")
	rig := &testserver.RoleRouteReplies{Database: f.Tour.Database}
	if session, state, _ := rig.MessageAttempt(t, notice); session != "" || state != "pending" {
		t.Fatalf("the issue role delivery = %q, %q, want an unpinned pending attempt", session, state)
	}
	see := func(caller testserver.TourCaller, want bool) {
		t.Helper()
		snapshot := testserver.ReadPeopleSnapshot(t, f.Tour, f.Issue, caller).People
		seen := false
		for _, row := range snapshot.Notices {
			seen = seen || row.ID == notice.ID && row.Recipient == recipient
		}
		if seen != want {
			t.Errorf("session %s sees notice %s = %t, want %t", caller.Token, notice.ID, seen, want)
		}
	}
	const nextSession = "ses_snapshot_next_architect"
	next := testserver.PeopleSession(t, f.Tour, f.Issue, nextSession)
	see(next, false)
	see(f.Architect, true)
	apitest.WantStatus(t, "publish the next architect", testserver.PeopleRequest(t, f.Tour, http.MethodPut, f.Path+"/role-holder-session-set",
		f.Daemon, map[string]any{
			"holders": []legionkit.IssueRoleHolderSetEntryForTest{{Role: "architect", Session: nextSession}},
			"actor":   map[string]string{"kind": "session", "id": core.LegionDaemonSessionOfForTest(f.Issue.Key)},
		}), http.StatusOK)
	see(f.Architect, false)
	see(next, true)
}

// An agent in a free place of its issue's pod holds its role under the place's claim, and the page
// addresses the role by that claim: the agent's own workflow read lists a message that waits there.
func TestWorkflowPeopleListsARoleNoticeForItsHolderInAFreePlace(t *testing.T) {
	t.Parallel()
	f := testserver.NewPeopleReviewFixture(t)
	const placed = "ses_snapshot_placed_retro"
	place := testserver.ClaimTokenOf(f.Issue.Key, "place-1")
	retro := testserver.PeopleSession(t, f.Tour, f.Issue, placed)
	apitest.WantStatus(t, "publish the retro in a free place", testserver.PeopleRequest(t, f.Tour, http.MethodPut, f.Path+"/role-holder-session-set",
		f.Daemon, map[string]any{
			"holders": []legionkit.IssueRoleHolderSetEntryForTest{
				{Role: "architect", Session: apitest.TourSession}, {Role: "retro", Session: placed, Claim: place},
			},
			"actor": map[string]string{"kind": "session", "id": core.LegionDaemonSessionOfForTest(f.Issue.Key)},
		}), http.StatusOK)
	recipient := "role:" + place
	notice := apitest.CreateIssueMessage(t, f.Tour.Handler, f.Issue.Key, map[string]any{
		"body": "How did the run go?", "target": recipient, "delivery": "btw",
	}, "alice")
	rig := &testserver.RoleRouteReplies{Database: f.Tour.Database}
	if session, state, _ := rig.MessageAttempt(t, notice); session != "" || state != "pending" {
		t.Fatalf("the delivery to %s = %q, %q, want an unpinned pending attempt", recipient, session, state)
	}
	for _, reader := range []struct {
		caller testserver.TourCaller
		want   bool
	}{{retro, true}, {f.Architect, false}} {
		seen := false
		for _, row := range testserver.ReadPeopleSnapshot(t, f.Tour, f.Issue, reader.caller).People.Notices {
			seen = seen || row.ID == notice.ID && row.Recipient == recipient
		}
		if seen != reader.want {
			t.Errorf("session %s sees the notice to %s = %t, want %t", reader.caller.Token, recipient, seen, reader.want)
		}
	}
}

func TestWorkflowSnapshotAskCarriesItsExactCurrentWait(t *testing.T) {
	t.Parallel()
	f := testserver.NewPeopleReviewFixture(t)
	ask, wait := f.Wait(t)
	other := f.Open(t)
	opening := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.opened")
	f.Answer(t, ask, f.Person, "Use the release branch.", nil)
	answer := testserver.PeopleAskEvent(t, f.Tour, f.Issue.Key, ask.ID, "ask.answered")
	receipt := apitest.DecodeBody[apitest.PeopleTestWait](t, apitest.WantStatus(t, "acknowledge the answer", testserver.PeopleRequest(t, f.Tour, http.MethodPut,
		f.Path+"/workflow/waits/"+wait+"/acknowledgement", f.Architect,
		map[string]any{"answer_event_id": answer.ID, "disposition": "received"}), http.StatusOK))

	got := testserver.ReadPeopleSnapshot(t, f.Tour, f.Issue, f.Architect)
	if len(got.Asks) != 2 || len(got.People.Asks) != 2 || len(got.People.Waits) != 1 {
		t.Fatalf("root asks = %+v, people asks = %+v, waits = %+v", got.Asks, got.People.Asks, got.People.Waits)
	}
	for _, row := range got.Asks {
		switch row.ID {
		case ask.ID:
			if row.Wait == nil || row.Revision != opening.Seq || row.Wait.AskRevision != opening.Seq || row.Wait.ID != wait ||
				row.Wait.Declared == nil || row.Wait.Declared.Seq <= opening.Seq ||
				row.Wait.Answer == nil || row.Wait.Answer.ID != answer.ID || row.Wait.AckID == nil ||
				*row.Wait.AckID != receipt.Acknowledged.ID || row.Wait.TaskKey != nil || row.Wait.Attempt != nil {
				t.Errorf("the root ask doesn't carry its exact issue wait: %+v, wait=%+v", row, row.Wait)
			}
		case other.ID:
			if row.Wait != nil {
				t.Errorf("an ask with no declaration got the other ask's wait: %+v", row.Wait)
			}
		default:
			t.Errorf("root asks contains unexpected id %s", row.ID)
		}
	}
}

func TestWorkflowPeopleUnpinnedDirectNoticeNeedsExactIntent(t *testing.T) {
	t.Parallel()
	f := testserver.NewPeopleReviewFixture(t)
	const recipient = "ses_snapshot_direct"
	caller := testserver.PeopleSession(t, f.Tour, f.Issue, recipient)
	post := func() model.Message {
		t.Helper()
		return apitest.CreateIssueMessage(t, f.Tour.Handler, f.Issue.Key, map[string]any{
			"body": "Release details", "target": "session:" + recipient, "delivery": "btw",
		}, "alice")
	}
	owned, missing := post(), post()
	rig := &testserver.RoleRouteReplies{Database: f.Tour.Database}
	for _, row := range []model.Message{owned, missing} {
		if session, state, _ := rig.MessageAttempt(t, row); session != "" || state != "pending" {
			t.Fatalf("message %s has %q, %q, want unpinned and pending", row.ID, session, state)
		}
	}
	testserver.RemoveMessageIntent(t, rig, missing.ID)
	got := testserver.ReadPeopleSnapshot(t, f.Tour, f.Issue, caller).People.Notices
	if len(got) != 1 || got[0].ID != owned.ID {
		t.Fatalf("recipient sees %+v, want only the attempt named by its committed intent %s", got, owned.ID)
	}
}

func TestWorkflowPeopleDoesNotAssignAKeptRoleReceiptToTheFormerHolder(t *testing.T) {
	t.Parallel()
	const role, former, current = "moved-workflow-role", "ses_kept_old_holder", "ses_kept_new_holder"
	listener := apitest.NewRoleRouteListener(t)
	listener.Claim(role, former, true)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			listener.Serve(w, r)
			return
		}
		var send struct {
			Session string `json:"target_session"`
			Role    string `json:"role"`
		}
		if err := json.NewDecoder(r.Body).Decode(&send); err != nil || send.Session != former {
			t.Errorf("delivery send = %+v, %v, want the resolved session %s", send, err, former)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if send.Role == "" {
			core.WriteJSON(w, http.StatusOK, map[string]any{
				"event_id": "direct-to-former", "recipient": former, "state": "connected",
			})
			return
		}
		if send.Role != role {
			t.Errorf("role send targets %q, want %q", send.Role, role)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		listener.Claim(role, current, true)
		core.WriteJSON(w, http.StatusAccepted, map[string]any{
			"event_id": "kept-for-role", "recipient": former, "holder": current, "kept": true,
			"kept_until": time.Now().Add(time.Hour).UnixMilli(),
		})
	}))
	t.Cleanup(endpoint.Close)
	brokered := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{EnvoyURL: endpoint.URL, Relay: true})
	issue := apitest.CreateInteractionIssue(t, brokered.Handler, apitest.BrokerTestProject, "Notice pin on a moved role", "before")
	post := func(target, wantState string) string {
		t.Helper()
		message := apitest.CreateIssueMessage(t, brokered.Handler, issue.Key, map[string]any{
			"target": target, "body": "An issue message", "delivery": "btw",
		}, "alice")
		attempt := testserver.SettledMessageDelivery(t, brokered.Database, message.ID, 1)
		if attempt.SessionID != former || attempt.State != "sent" {
			t.Fatalf("attempt = %+v, want sent with its original pin %s", attempt, former)
		}
		var state string
		var receipt int64
		if err := brokered.Database.Pool.QueryRow(t.Context(), `
			select state, receipt_event_id from delivery_intents
			where post_kind = 'comment' and post_id = $1 and target = $2 and attempt = 1
		`, message.ID, target).Scan(&state, &receipt); err != nil || receipt <= 0 || state != wantState {
			t.Fatalf("delivery of %s intent = %q, receipt %d, err %v, want %s with its exact receipt", message.ID, state, receipt, err, wantState)
		}
		return message.ID
	}
	direct := post("session:"+former, "sent")
	kept := post("role:"+role, "kept")
	caller := testserver.NewBrokerCaller(t)
	const token = "notice-kept-original-pin"
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session = former
	brokered.Broker.Says(token, answer)
	response := brokered.Serve(caller.Presenting(t, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", token, nil))
	got := apitest.DecodeBody[apitest.PeopleSnapshotRead](t, apitest.WantStatus(t, "read the workflow snapshot as the former holder", response, http.StatusOK))
	var ids []string
	for _, notice := range got.People.Notices {
		ids = append(ids, notice.ID)
	}
	if !slices.Contains(ids, direct) || slices.Contains(ids, kept) {
		t.Fatalf("former holder saw %v, want its committed direct notice %s and no role-kept notice %s", ids, direct, kept)
	}
}
