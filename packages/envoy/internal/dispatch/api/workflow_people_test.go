package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type peopleSnapshotRead struct {
	Asks []struct {
		peopleTestAsk
		Wait *struct {
			peopleTestWait
			Declared *peopleTestSource `json:"declared"`
			AckID    *int64            `json:"acknowledged_event_id"`
			TaskKey  *string           `json:"task_key"`
			Attempt  *string           `json:"attempt"`
		} `json:"wait"`
	} `json:"asks"`
	People *struct {
		Asks      []peopleTestAsk `json:"asks"`
		Approvals []struct {
			Artifact string                `json:"artifact_id"`
			Review   *model.ArtifactReview `json:"review"`
		} `json:"approvals"`
		Waits  []peopleTestWait `json:"waits"`
		Status struct {
			Value   string            `json:"value"`
			Changed *peopleTestSource `json:"changed"`
		} `json:"status"`
		Notices []struct {
			ID        string `json:"id"`
			Recipient string `json:"recipient"`
			Attempt   int    `json:"attempt"`
			SourceID  string `json:"source_id"`
		} `json:"notices"`
	} `json:"people"`
}

type peopleTestAsk struct {
	ID       string            `json:"id"`
	Link     string            `json:"link"`
	Kind     string            `json:"kind"`
	State    string            `json:"state"`
	Author   model.Actor       `json:"author"`
	Opened   peopleTestSource  `json:"opened"`
	Answered *peopleTestSource `json:"answered"`
	Answer   *model.AskAnswer  `json:"answer"`
	Revision int               `json:"revision"`
}

type peopleTestWait struct {
	ID           string            `json:"id"`
	AskID        string            `json:"ask_id"`
	AskRevision  int               `json:"ask_revision"`
	Link         string            `json:"link"`
	Answer       *peopleTestSource `json:"answered"`
	Acknowledged *peopleTestSource `json:"acknowledged"`
	Disposition  string            `json:"disposition"`
	Current      bool              `json:"current"`
}

type peopleTestSource struct {
	ID    int64       `json:"event_id"`
	Seq   int         `json:"sequence"`
	At    time.Time   `json:"at"`
	Actor model.Actor `json:"actor"`
}

func readPeopleSnapshot(t *testing.T, tour *routeTour, issue tourIssue, caller tourCaller) peopleSnapshotRead {
	t.Helper()
	read := peopleRequest(t, tour, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", caller, nil)
	if read.Code != http.StatusOK {
		t.Fatalf("workflow people snapshot unavailable for %s: status=%d body=%s", issue.Key, read.Code, read.Body.String())
	}
	snapshot := decodeBody[peopleSnapshotRead](t, read)
	if snapshot.People == nil {
		t.Fatalf("workflow snapshot for %s has no people field: %s", issue.Key, read.Body.String())
	}
	return snapshot
}

func peopleRequest(t *testing.T, tour *routeTour, method, path string, caller tourCaller, body any) *httptest.ResponseRecorder {
	t.Helper()
	return tour.serve(tour.request(t, apiRoute{routeRow: routeRow{Method: method, Pattern: path}}, tourRequest{As: caller, Body: body}, ""))
}

func peopleSession(t *testing.T, tour *routeTour, issue tourIssue, session string) tourCaller {
	t.Helper()
	caller := newBrokerCaller(t)
	answer := liveNamedToken(caller.jkt)
	answer.Projects, answer.Session = []string{legionProjectOf(issue.Key)}, session
	tour.brokerSays(session, answer)
	return tourCaller{Token: session, Broker: caller}
}

func peopleAskEvent(t *testing.T, tour *routeTour, issue, ask, kind string) peopleTestSource {
	t.Helper()
	var source peopleTestSource
	err := tour.database.Pool.QueryRow(t.Context(), `
		select id, seq, created_at, actor from events
		where issue_key = $1 and type = $2 and payload->>'id' = $3
	`, issue, kind, ask).Scan(&source.ID, &source.Seq, &source.At, &source.Actor)
	if err != nil {
		t.Fatalf("read real %s for %s: %v", kind, ask, err)
	}
	if source.ID <= 0 || source.Seq <= 0 || source.At.IsZero() {
		t.Fatalf("real %s for %s has incomplete provenance: %+v", kind, ask, source)
	}
	return source
}

func TestWorkflowPeopleKeepsAnsweredWaitWhileAnotherAskOpens(t *testing.T) {
	tour := newRouteTour(t)
	issue := tour.issue(t)
	asker := peopleSession(t, tour, issue, tourSession)
	person := tourPerson("alice")
	open := func(question string) string {
		resp := peopleRequest(t, tour, http.MethodPost, "/api/v2/issues/"+issue.Key+"/asks", asker, map[string]any{
			"question": question, "actor": map[string]string{"kind": "session", "id": tourSession},
		})
		row := decodeBody[model.Ask](t, wantStatus(t, "open question", resp, http.StatusCreated))
		if row.ID == "" {
			t.Fatalf("question response has no ID: %s", resp.Body.String())
		}
		return row.ID
	}
	first := open("Which branch ships?")
	answerPath := "/api/v2/asks/" + first + "/state"
	answer := map[string]any{"state": "answered", "text": "The release branch.", "expected_edited_at": nil}
	wantStatus(t, "answer first question", peopleRequest(t, tour, http.MethodPut, answerPath, person, answer), http.StatusOK)
	opened := peopleAskEvent(t, tour, issue.Key, first, "ask.opened")
	answered := peopleAskEvent(t, tour, issue.Key, first, "ask.answered")
	second := open("Which canary gets it?")
	wantStatus(t, "read back a late repeat of the first answer", peopleRequest(t, tour, http.MethodPut, answerPath, person, answer), http.StatusOK)
	var repeatedEvents int
	if err := tour.database.Pool.QueryRow(t.Context(), `
		select count(*) from events where issue_key = $1 and type = 'ask.answered' and payload->>'id' = $2
	`, issue.Key, first).Scan(&repeatedEvents); err != nil || repeatedEvents != 1 {
		t.Fatalf("the repeated answer left %d answer events, want one: %v", repeatedEvents, err)
	}
	people := readPeopleSnapshot(t, tour, issue, person).People
	if len(people.Asks) != 2 || people.Notices == nil {
		t.Fatalf("got %d asks and notices %v, want both asks and an available notice result", len(people.Asks), people.Notices)
	}
	firstAt := slices.IndexFunc(people.Asks, func(row peopleTestAsk) bool { return row.ID == first })
	if firstAt < 0 {
		t.Fatalf("snapshot dropped answered ask %s: %+v", first, people.Asks)
	}
	old, next := people.Asks[firstAt], people.Asks[1-firstAt]
	if old.Link != "dispatch://"+issue.Key+"/ask/"+first || old.Kind != "question" || old.State != "answered" || old.Author.Kind != "session" || old.Author.ID != tourSession || old.Opened.ID != opened.ID || old.Opened.Seq != opened.Seq {
		t.Errorf("first question = %+v, opened by %s at %+v", old, tourSession, opened)
	}
	if old.Answered == nil || old.Answered.ID != answered.ID || old.Answered.Seq != answered.Seq || !old.Answered.At.Equal(answered.At) || old.Answered.Actor.Kind != "user" || old.Answered.Actor.ID != "alice" || old.Answer == nil || old.Answer.Text == nil || *old.Answer.Text != "The release branch." {
		t.Errorf("first answer = %+v source %+v, want the answer by alice at %+v", old.Answer, old.Answered, answered)
	}
	if next.ID != second || next.State != "open" || next.Answer != nil || next.Answered != nil || next.Opened.Seq <= answered.Seq {
		t.Errorf("second ask = %+v, want an open question after the first answer at %d", next, answered.Seq)
	}
	daemon := outageByItsDaemon(t, tour, legionProjectOf(issue.Key), nil).As
	wantStatus(t, "publish the proven architect of the issue", peopleRequest(t, tour, http.MethodPut,
		"/api/v2/issues/"+issue.Key+"/role-holder-session-set", daemon, map[string]any{
			"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: tourSession}},
			"actor":   map[string]string{"kind": "session", "id": legionDaemonSessionOf(issue.Key)},
		}), http.StatusOK)
	register := func(id, ask string, revision int, caller tourCaller) *httptest.ResponseRecorder {
		return peopleRequest(t, tour, http.MethodPut, "/api/v2/issues/"+issue.Key+"/workflow/waits/"+id, caller,
			map[string]any{"ask_id": ask, "ask_revision": revision})
	}
	firstWait, nextWait := uuid.NewString(), uuid.NewString()
	wantStatus(t, "refuse to declare a wait without the architect's credential", register(firstWait, first, old.Revision, person), http.StatusForbidden)
	firstReceipt := decodeBody[peopleTestWait](t, wantStatus(t, "declare the already-answered wait", register(firstWait, first, old.Revision, asker), http.StatusOK))
	if firstReceipt.ID != firstWait || firstReceipt.AskID != first || firstReceipt.AskRevision != old.Revision || firstReceipt.Link != old.Link || firstReceipt.Answer == nil || firstReceipt.Answer.Seq != answered.Seq {
		t.Fatalf("wait declared after its answer = %+v, want exact wait and answer at %d", firstReceipt, answered.Seq)
	}
	wantStatus(t, "declare the newer wait", register(nextWait, second, next.Revision, asker), http.StatusOK)
	wantStatus(t, "repeat the original declaration", register(firstWait, first, old.Revision, asker), http.StatusOK)
	wantStatus(t, "refuse altered provenance on a repeat", register(firstWait, second, next.Revision, asker), http.StatusConflict)
	waits := readPeopleSnapshot(t, tour, issue, person).People.Waits
	hasFirst := slices.ContainsFunc(waits, func(wait peopleTestWait) bool {
		return wait.ID == firstWait && wait.Current && wait.Answer != nil && wait.Answer.ID == answered.ID
	})
	hasNext := slices.ContainsFunc(waits, func(wait peopleTestWait) bool {
		return wait.ID == nextWait && wait.Current && wait.AskID == second && wait.Answer == nil
	})
	if !hasFirst || !hasNext {
		t.Fatalf("waits = %+v, want the exact first resolution and unanswered newer wait", waits)
	}
	notices := readPeopleSnapshot(t, tour, issue, asker).People.Notices
	if len(notices) != 1 || notices[0].ID != firstWait || notices[0].SourceID != first || notices[0].Recipient != "role:architect" {
		t.Fatalf("architect notices = %+v, want the answered wait %s", notices, firstWait)
	}
	ack := func(id string, event int64, caller tourCaller) *httptest.ResponseRecorder {
		t.Helper()
		return peopleRequest(t, tour, http.MethodPut, "/api/v2/issues/"+issue.Key+"/workflow/waits/"+id+"/acknowledgement",
			caller, map[string]any{"answer_event_id": event, "disposition": "received"})
	}
	wantStatus(t, "refuse answer event from an unrelated wait", ack(nextWait, answered.ID, asker), http.StatusConflict)
	wantStatus(t, "refuse acknowledgement by a reader other than the architect", ack(firstWait, answered.ID, person), http.StatusForbidden)
	receipt := decodeBody[peopleTestWait](t, wantStatus(t, "acknowledge exact wait answer", ack(firstWait, answered.ID, asker), http.StatusOK))
	repeated := decodeBody[peopleTestWait](t, wantStatus(t, "recover exact wait acknowledgement", ack(firstWait, answered.ID, asker), http.StatusOK))
	if receipt.Acknowledged == nil || repeated.Acknowledged == nil || receipt.Acknowledged.ID != repeated.Acknowledged.ID || receipt.Disposition != "received" {
		t.Fatalf("acknowledgement and repeat = %+v and %+v", receipt, repeated)
	}
	if got := readPeopleSnapshot(t, tour, issue, asker).People.Notices; got == nil || len(got) != 0 {
		t.Fatalf("acknowledged wait still appears in notices: %+v", got)
	}
}

func TestWorkflowPeopleKeepsAnOwedNoticeAcrossAnUnrelatedAck(t *testing.T) {
	tour := newRouteTour(t)
	issue := tour.issue(t)
	first := tour.targetedMessage(t, issue)
	second := tour.targetedMessage(t, issue)
	recipient := peopleSession(t, tour, issue, tourRecipient)
	other := peopleSession(t, tour, issue, tourSession)
	reply := func(message, session string, caller tourCaller) *httptest.ResponseRecorder {
		return peopleRequest(t, tour, http.MethodPost, "/api/v2/messages/"+message+"/replies", caller, map[string]any{
			"attempt": 1, "body": "Got it.", "actor": map[string]string{"kind": "session", "id": session},
		})
	}
	wrong := reply(second, tourSession, other)
	wantStatus(t, "refuse right notice from wrong recipient", wrong, http.StatusForbidden)
	wantStatus(t, "acknowledge only the first notice", reply(first, tourRecipient, recipient), http.StatusCreated)
	wantStatus(t, "repeat an acknowledgement", reply(first, tourRecipient, recipient), http.StatusOK)
	got := readPeopleSnapshot(t, tour, issue, recipient).People.Notices
	if len(got) != 1 || got[0].ID != second || got[0].Recipient != "session:"+tourRecipient || got[0].Attempt != 1 {
		t.Fatalf("recipient sees %+v, want only the second notice %s attempt 1", got, second)
	}
	if got := readPeopleSnapshot(t, tour, issue, other).People.Notices; got == nil || len(got) != 0 {
		t.Errorf("unrelated reader sees %+v, want an available empty result", got)
	}
	wantStatus(t, "acknowledge the second notice", reply(second, tourRecipient, recipient), http.StatusCreated)
	if got := readPeopleSnapshot(t, tour, issue, recipient).People.Notices; got == nil || len(got) != 0 {
		t.Errorf("after the matching reply, notices = %+v, want an available empty result", got)
	}
	person := tourPerson("alice")
	personIssue := tour.issue(t)
	const replySession = "session-people-inbox"
	replier := peopleSession(t, tour, personIssue, replySession)
	messagePath := "/api/v2/issues/" + personIssue.Key + "/messages"
	root := decodeBody[model.Message](t, wantStatus(t, "post a person's issue message", peopleRequest(t, tour,
		http.MethodPost, messagePath, person, map[string]string{"body": "What did the canary show?"}), http.StatusCreated))
	postReply := func(text string) model.Message {
		t.Helper()
		return decodeBody[model.Message](t, wantStatus(t, "post an agent reply for the person", peopleRequest(t, tour,
			http.MethodPost, messagePath, replier, map[string]any{"body": text, "in_reply_to": root.ID,
				"actor": map[string]string{"kind": "session", "id": replySession}}), http.StatusCreated))
	}
	before := postReply("The canary passed.")
	after := postReply("The rollout passed too.")
	mark := func(through time.Time) {
		t.Helper()
		wantStatus(t, "record exactly which person notice was read", peopleRequest(t, tour, http.MethodPatch,
			"/api/v2/me/marks/thread/"+root.ID, person, map[string]string{"read_through": through.Format(time.RFC3339Nano)}), http.StatusOK)
	}
	mark(before.CreatedAt)
	forPerson := readPeopleSnapshot(t, tour, personIssue, person).People.Notices
	if len(forPerson) != 1 || forPerson[0].ID != root.ID || forPerson[0].SourceID != after.ID || forPerson[0].Recipient != "user:alice" {
		t.Fatalf("old read mark left %+v, want alice's newer notice %s", forPerson, after.ID)
	}
	if forAgent := readPeopleSnapshot(t, tour, personIssue, replier).People.Notices; len(forAgent) != 0 {
		t.Fatalf("an agent received the person's unread thread: %+v", forAgent)
	}
	mark(after.CreatedAt)
	if forPerson = readPeopleSnapshot(t, tour, personIssue, person).People.Notices; forPerson == nil || len(forPerson) != 0 {
		t.Fatalf("read-through the actual notice left %+v", forPerson)
	}
}

func TestWorkflowPeopleWritesOnlyHoldTheirOwnIssue(t *testing.T) {
	tour := newRouteTour(t)
	a := tour.issue(t)
	person := tourPerson("alice")
	b := decodeBody[tourIssue](t, wantStatus(t, "create B in A's project", peopleRequest(t, tour, http.MethodPost,
		"/api/v1/issues", person, map[string]string{"project": legionProjectOf(a.Key), "title": "Independent issue"}), http.StatusCreated))
	pending, err := tour.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer pending.Rollback(t.Context())
	if err := store.LockOwner(t.Context(), pending, store.IssueOwner(a.Key)); err != nil {
		t.Fatal(err)
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	writeA := tour.request(t, apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: "/api/v2/issues/" + a.Key + "/asks"}},
		tourRequest{As: person, Body: map[string]string{"question": "Is A ready?"}}, "")
	go func() { done <- tour.serve(writeA) }()
	storetest.WaitForLockWaiters(t, pending, 1)
	ask := peopleRequest(t, tour, http.MethodPost, "/api/v2/issues/"+b.Key+"/asks", person, map[string]string{"question": "Is B ready?"})
	wantStatus(t, "B's question while A is held", ask, http.StatusCreated)
	message := tour.targetedMessage(t, b)
	select {
	case early := <-done:
		t.Fatalf("A's question escaped its owner lock: %d %s", early.Code, early.Body.String())
	default:
	}
	if err := pending.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "A's question after releasing its lock", testwait.Receive(t, "A's write after unlocking", done), http.StatusCreated)
	recipient := peopleSession(t, tour, b, tourRecipient)
	people := readPeopleSnapshot(t, tour, b, recipient).People
	if len(people.Asks) != 1 || len(people.Notices) != 1 || people.Notices[0].ID != message {
		t.Fatalf("B's committed facts = %+v, want its question and its message %s", people, message)
	}
}

func TestWorkflowPeopleKeepsApprovalAndStatusAtTheirStandingRevisions(t *testing.T) {
	tour := newRouteTour(t)
	issue := tour.issue(t)
	person := tourPerson("alice")
	ask := requestApproval(t, tour.handler, issue.Document)
	review := reviewDocument(t, tour.handler, issue.Document, "alice", "approved", "")
	if ask.ID == "" || review.ID == "" || review.Version != 1 {
		t.Fatalf("approval request/review = %+v / %+v", ask, review)
	}
	issuePath := "/api/v1/issues/" + issue.Key
	wantStatus(t, "park issue after approval", peopleRequest(t, tour, http.MethodPatch, issuePath, person, map[string]string{"status": "backlog"}), http.StatusOK)
	var statusSeq int
	if err := tour.database.Pool.QueryRow(t.Context(), `
		select seq from events where issue_key = $1 and type = 'issue.updated' and payload->'changed' @> '["status"]'
		order by seq desc limit 1
	`, issue.Key).Scan(&statusSeq); err != nil || statusSeq <= 0 {
		t.Fatalf("read the real status change: seq=%d error=%v", statusSeq, err)
	}
	wantStatus(t, "retitle without moving status", peopleRequest(t, tour, http.MethodPatch, issuePath, person, map[string]string{"title": "Another title"}), http.StatusOK)
	people := readPeopleSnapshot(t, tour, issue, person).People
	if people.Status.Value != "backlog" || people.Status.Changed == nil || people.Status.Changed.Seq != statusSeq || people.Status.Changed.Actor.ID != "alice" {
		t.Errorf("standing status = %+v, want backlog from alice at sequence %d", people.Status, statusSeq)
	}
	if len(people.Approvals) != 1 || people.Approvals[0].Artifact != issue.Document || people.Approvals[0].Review == nil || people.Approvals[0].Review.ID != review.ID || people.Approvals[0].Review.Version != 1 || people.Approvals[0].Review.State != "approved" {
		t.Errorf("standing approvals = %+v, want review %s on version 1 of %s", people.Approvals, review.ID, issue.Document)
	}
	missing := peopleRequest(t, tour, http.MethodGet, "/api/v2/issues/"+legionProjectOf(issue.Key)+"-99999/workflow", person, nil)
	wantStatus(t, "an unavailable issue has no empty workflow snapshot", missing, http.StatusNotFound)
}

func TestWorkflowPeopleDoesNotDropAnAnswerToAnEarlierDeclaredWait(t *testing.T) {
	tour := newRouteTour(t)
	issue := tour.issue(t)
	architect := peopleSession(t, tour, issue, tourSession)
	person := tourPerson("alice")
	daemon := outageByItsDaemon(t, tour, legionProjectOf(issue.Key), nil).As
	issuePath := "/api/v2/issues/" + issue.Key
	wantStatus(t, "publish the architect", peopleRequest(t, tour, http.MethodPut, issuePath+"/role-holder-session-set", daemon, map[string]any{
		"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: tourSession}},
		"actor":   map[string]string{"kind": "session", "id": legionDaemonSessionOf(issue.Key)},
	}), http.StatusOK)

	declare := func(question string) (string, string) {
		t.Helper()
		opened := peopleRequest(t, tour, http.MethodPost, issuePath+"/asks", architect, map[string]any{
			"question": question,
			"actor":    map[string]string{"kind": "session", "id": tourSession},
		})
		ask := decodeBody[model.Ask](t, wantStatus(t, "open question", opened, http.StatusCreated))
		source := peopleAskEvent(t, tour, issue.Key, ask.ID, "ask.opened")
		wait := uuid.NewString()
		wantStatus(t, "declare wait before its answer", peopleRequest(t, tour, http.MethodPut, issuePath+"/workflow/waits/"+wait, architect,
			map[string]any{"ask_id": ask.ID, "ask_revision": source.Seq}), http.StatusOK)
		return ask.ID, wait
	}
	firstAsk, firstWait := declare("Which release branch should ship?")
	secondAsk, secondWait := declare("Which canary should receive it?")
	wantStatus(t, "answer the first of the two waiting questions", peopleRequest(t, tour, http.MethodPut,
		"/api/v2/asks/"+firstAsk+"/state", person, map[string]any{
			"state": "answered", "text": "The release branch.", "expected_edited_at": nil,
		}), http.StatusOK)
	answer := peopleAskEvent(t, tour, issue.Key, firstAsk, "ask.answered")
	snapshot := readPeopleSnapshot(t, tour, issue, architect).People
	if !slices.ContainsFunc(snapshot.Waits, func(wait peopleTestWait) bool {
		return wait.ID == firstWait && wait.AskID == firstAsk && wait.Answer != nil && wait.Answer.ID == answer.ID
	}) {
		t.Fatalf("the first wait lost its answer when the second wait was declared: waits=%+v, answer=%+v", snapshot.Waits, answer)
	}
	if !slices.ContainsFunc(snapshot.Waits, func(wait peopleTestWait) bool {
		return wait.ID == secondWait && wait.AskID == secondAsk && wait.Answer == nil
	}) {
		t.Fatalf("the second wait did not remain unanswered: %+v", snapshot.Waits)
	}
	if len(snapshot.Notices) != 1 || snapshot.Notices[0].ID != firstWait || snapshot.Notices[0].SourceID != firstAsk {
		t.Fatalf("the architect is owed the first wait's answer: %+v", snapshot.Notices)
	}
}

type peopleReviewFixture struct {
	tour      *routeTour
	issue     tourIssue
	architect tourCaller
	daemon    tourCaller
	person    tourCaller
	path      string
}

func newPeopleReviewFixture(t *testing.T) peopleReviewFixture {
	t.Helper()
	tour := newRouteTour(t)
	issue := tour.issue(t)
	return peopleReviewFixtureFor(t, tour, issue, tourSession, peopleSession(t, tour, issue, tourSession))
}

func peopleReviewFixtureFor(t *testing.T, tour *routeTour, issue tourIssue, session string, architect tourCaller) peopleReviewFixture {
	t.Helper()
	path := "/api/v2/issues/" + issue.Key
	daemon := outageByItsDaemon(t, tour, legionProjectOf(issue.Key), nil).As
	publishPeopleArchitect(t, tour, issue.Key, session, daemon)
	return peopleReviewFixture{tour: tour, issue: issue, architect: architect, daemon: daemon, person: tourPerson("alice"), path: path}
}

func publishPeopleArchitect(t *testing.T, tour *routeTour, issue, session string, daemon tourCaller) {
	t.Helper()
	wantStatus(t, "publish architect", peopleRequest(t, tour, http.MethodPut, "/api/v2/issues/"+issue+"/role-holder-session-set", daemon, map[string]any{
		"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: session}},
		"actor":   map[string]string{"kind": "session", "id": legionDaemonSessionOf(issue)},
	}), http.StatusOK)
}

func (f peopleReviewFixture) open(t *testing.T) model.Ask {
	t.Helper()
	return decodeBody[model.Ask](t, wantStatus(t, "open ask", peopleRequest(t, f.tour, http.MethodPost, f.path+"/asks",
		f.architect, map[string]string{"question": "Which branch should ship?"}), http.StatusCreated))
}

func (f peopleReviewFixture) declaration(t *testing.T, ask model.Ask, wait string, extra map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body := map[string]any{"ask_id": ask.ID, "ask_revision": peopleAskEvent(t, f.tour, f.issue.Key, ask.ID, "ask.opened").Seq}
	for key, value := range extra {
		body[key] = value
	}
	return peopleRequest(t, f.tour, http.MethodPut, f.path+"/workflow/waits/"+wait, f.architect, body)
}

func (f peopleReviewFixture) wait(t *testing.T) (model.Ask, string) {
	t.Helper()
	ask, wait := f.open(t), uuid.NewString()
	wantStatus(t, "declare the ask wait", f.declaration(t, ask, wait, nil), http.StatusOK)
	return ask, wait
}

func (f peopleReviewFixture) answer(t *testing.T, ask model.Ask, caller tourCaller, text string, prior *time.Time) model.Ask {
	t.Helper()
	body := map[string]any{"state": "answered", "text": text, "expected_edited_at": nil}
	if prior != nil {
		body["expected_answer_at"] = prior.Format(time.RFC3339Nano)
	}
	return decodeBody[model.Ask](t, wantStatus(t, "answer the ask", peopleRequest(t, f.tour, http.MethodPut,
		"/api/v2/asks/"+ask.ID+"/state", caller, body), http.StatusOK))
}

func (f peopleReviewFixture) requireOwed(t *testing.T, wait string, source peopleTestSource) {
	t.Helper()
	got := readPeopleSnapshot(t, f.tour, f.issue, f.architect).People
	at := slices.IndexFunc(got.Waits, func(w peopleTestWait) bool { return w.ID == wait })
	if at < 0 || got.Waits[at].Answer == nil || got.Waits[at].Answer.ID != source.ID ||
		got.Waits[at].Answer.Seq != source.Seq || got.Waits[at].Answer.Actor.ID != source.Actor.ID ||
		!got.Waits[at].Answer.At.Equal(source.At) {
		t.Fatalf("wait %s has no matching person action at %+v: %+v", wait, source, got.Waits)
	}
	if !slices.ContainsFunc(got.Notices, func(n struct {
		ID        string `json:"id"`
		Recipient string `json:"recipient"`
		Attempt   int    `json:"attempt"`
		SourceID  string `json:"source_id"`
	}) bool {
		return n.ID == wait && n.Recipient == "role:architect"
	}) {
		t.Fatalf("architect isn't owed the wait %s action: %+v", wait, got.Notices)
	}
}

func TestWorkflowWaitRequiresADaemonProvenArchitect(t *testing.T) {
	f := newPeopleReviewFixture(t)
	answered, wait := f.wait(t)
	f.answer(t, answered, f.person, "Ship the release branch.", nil)
	answer := peopleAskEvent(t, f.tour, f.issue.Key, answered.ID, "ask.answered")
	newAsk := f.open(t)
	revision := peopleAskEvent(t, f.tour, f.issue.Key, newAsk.ID, "ask.opened").Seq
	legacySession := "ses_legacy_wait_holder"
	legacy := peopleSession(t, f.tour, f.issue, legacySession)
	rolePath := f.path + "/role-holder-session-set"
	publication := map[string]any{
		"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: legacySession}},
		"actor":   daemonSessionOf(legionProjectOf(f.issue.Key)),
	}
	// A publication that proves no daemon session is refused now (ROLE_HOLDER_NOT_PROVEN), so the
	// legacy holder is published under proof and then stored as such a publication left it.
	wantStatus(t, "publish the holder", peopleRequest(t, f.tour, http.MethodPut, rolePath, f.daemon, publication), http.StatusOK)
	if tag, err := f.tour.database.Pool.Exec(t.Context(), `
		update issue_role_session_holders set daemon_proven = false
		where issue_key = $1 and role = 'architect' and session = $2`, f.issue.Key, legacySession); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed the legacy holder: rows=%d, err=%v", tag.RowsAffected(), err)
	}
	var proven, requiresProof bool
	err := f.tour.database.Pool.QueryRow(t.Context(), `
		select h.daemon_proven, p.proven_sessions
		from issue_role_session_holders h join issues i on i.key = h.issue_key
		join projects p on p.key = i.project_key
		where h.issue_key = $1 and h.role = 'architect' and h.session = $2
	`, f.issue.Key, legacySession).Scan(&proven, &requiresProof)
	if err != nil || proven || requiresProof {
		t.Fatalf("need a legacy-only holder in a project admitting legacy publications: proof=%t policy=%t error=%v", proven, requiresProof, err)
	}

	notices := readPeopleSnapshot(t, f.tour, f.issue, legacy).People.Notices
	if len(notices) != 0 {
		t.Errorf("the legacy holder received wait notices: %+v", notices)
	}
	newWaitPath := f.path + "/workflow/waits/" + uuid.NewString()
	declare := map[string]any{"ask_id": newAsk.ID, "ask_revision": revision}
	ackPath := f.path + "/workflow/waits/" + wait + "/acknowledgement"
	ack := map[string]any{"answer_event_id": answer.ID, "disposition": "received"}
	for operation, reply := range map[string]*httptest.ResponseRecorder{
		"declare": peopleRequest(t, f.tour, http.MethodPut, newWaitPath, legacy, declare),
		"ack":     peopleRequest(t, f.tour, http.MethodPut, ackPath, legacy, ack),
	} {
		if reply.Code != http.StatusForbidden {
			t.Errorf("the legacy holder could %s: status=%d body=%s", operation, reply.Code, reply.Body)
		} else if code, _ := refusalOf(t, reply); code != "ROLE_HOLDER_FORBIDDEN" {
			t.Errorf("the legacy holder's %s returned %s, want ROLE_HOLDER_FORBIDDEN", operation, code)
		}
	}
	if t.Failed() {
		return
	}

	wantStatus(t, "republish the same session under daemon proof",
		peopleRequest(t, f.tour, http.MethodPut, rolePath, f.daemon, publication), http.StatusOK)
	f.architect = legacy
	f.requireOwed(t, wait, answer)
	wrongKey := legacy
	wrongKey.Broker = newBrokerCaller(t)
	for _, attempt := range []struct {
		path string
		body map[string]any
	}{
		{newWaitPath, declare},
		{ackPath, ack},
	} {
		response := wantStatus(t, "refuse the architect token under a different proof key",
			peopleRequest(t, f.tour, http.MethodPut, attempt.path, wrongKey, attempt.body), http.StatusUnauthorized)
		if code, _ := refusalOf(t, response); code != "BROKER_TOKEN_KEY_MISMATCH" {
			t.Fatalf("%s returned %s, want BROKER_TOKEN_KEY_MISMATCH", attempt.path, code)
		}
	}
	wantStatus(t, "declare with daemon proof", peopleRequest(t, f.tour, http.MethodPut, newWaitPath, legacy, declare), http.StatusOK)
	wantStatus(t, "acknowledge with daemon proof", peopleRequest(t, f.tour, http.MethodPut, ackPath, legacy, ack), http.StatusOK)
}

func TestWorkflowPeopleHandOnPreservesDeclaredWait(t *testing.T) {
	f := newPeopleReviewFixture(t)
	ask, wait := f.wait(t)
	handAskOn(t, f.tour.handler, ask.ID, "bob", "alice")
	got := readPeopleSnapshot(t, f.tour, f.issue, f.architect).People
	if len(got.Waits) != 1 || !got.Waits[0].Current {
		t.Errorf("handing the same wording to Bob ended the current wait: %+v", got.Waits)
	}
	f.answer(t, ask, tourPerson("bob"), "The release branch.", nil)
	answer := peopleAskEvent(t, f.tour, f.issue.Key, ask.ID, "ask.answered")
	if answer.Actor.ID != "bob" {
		t.Fatalf("writer = %+v, want Bob", answer.Actor)
	}
	f.requireOwed(t, wait, answer)
}

func TestWorkflowPeoplePersonActionResolvesWait(t *testing.T) {
	for _, action := range []string{"resolved", "retracted", "comment"} {
		t.Run(action, func(t *testing.T) {
			f := newPeopleReviewFixture(t)
			ask, wait := f.wait(t)
			var source peopleTestSource
			if action == "comment" {
				posted := decodeBody[model.Comment](t, wantStatus(t, "reply in the ask thread",
					peopleRequest(t, f.tour, http.MethodPost, f.path+"/comments", f.person, map[string]string{
						"ask_id": ask.ID, "body": "Please list the candidate branches.",
					}), http.StatusCreated))
				source = peopleAskEvent(t, f.tour, f.issue.Key, posted.ID, "comment.created")
			} else {
				wantStatus(t, "close the ask as a person", peopleRequest(t, f.tour, http.MethodPut,
					"/api/v2/asks/"+ask.ID+"/state", f.person, map[string]string{
						"state": action, "reason": "Settled in the call.",
					}), http.StatusOK)
				source = peopleAskEvent(t, f.tour, f.issue.Key, ask.ID, "ask.resolved")
			}
			if source.Actor.Kind != "user" || source.Actor.ID != "alice" {
				t.Fatalf("person action writer = %+v", source.Actor)
			}
			f.requireOwed(t, wait, source)
		})
	}
}

func TestWorkflowPeopleAnswerReplacementOwesTheCurrentEvent(t *testing.T) {
	f := newPeopleReviewFixture(t)
	ask, wait := f.wait(t)
	first := f.answer(t, ask, f.person, "Use the release branch.", nil)
	firstEvent := peopleAskEvent(t, f.tour, f.issue.Key, ask.ID, "ask.answered")
	ack := func(source peopleTestSource) *httptest.ResponseRecorder {
		t.Helper()
		return peopleRequest(t, f.tour, http.MethodPut, f.path+"/workflow/waits/"+wait+"/acknowledgement", f.architect,
			map[string]any{"answer_event_id": source.ID, "disposition": "received"})
	}
	wantStatus(t, "acknowledge the original answer", ack(firstEvent), http.StatusOK)
	f.answer(t, ask, f.person, "Use main.", &first.Answer.At)
	var latest peopleTestSource
	if err := f.tour.database.Pool.QueryRow(t.Context(), `
		select id, seq, created_at, actor from events
		where issue_key = $1 and type = 'ask.answered' and payload->>'id' = $2 and seq > $3
	`, f.issue.Key, ask.ID, firstEvent.Seq).Scan(&latest.ID, &latest.Seq, &latest.At, &latest.Actor); err != nil {
		t.Fatalf("read the replacement answer event: %v", err)
	}
	f.requireOwed(t, wait, latest)
	wantStatus(t, "refuse an old acknowledgement after replacement", ack(firstEvent), http.StatusConflict)
	wantStatus(t, "acknowledge the replacement answer", ack(latest), http.StatusOK)
	if got := readPeopleSnapshot(t, f.tour, f.issue, f.architect).People.Notices; len(got) != 0 {
		t.Fatalf("an exact acknowledgement left notices %+v", got)
	}
}

func TestWorkflowPeopleDeadlineWinsBeforeALateAnswer(t *testing.T) {
	f := newPeopleReviewFixture(t)
	ask, wait := f.open(t), uuid.NewString()
	deadline := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
	input := map[string]any{"deadline": deadline}
	reply := wantStatus(t, "declare a due deadline", f.declaration(t, ask, wait, input), http.StatusOK)
	var saved struct {
		Deadline time.Time         `json:"deadline"`
		Declared *peopleTestSource `json:"declared"`
	}
	if err := json.Unmarshal(reply.Body.Bytes(), &saved); err != nil || !saved.Deadline.Equal(deadline) || saved.Declared == nil {
		t.Fatalf("deadline receipt = %s, want %s and its declaration event: %v", reply.Body, deadline, err)
	}
	wantStatus(t, "reject a changed deadline on the same id", f.declaration(t, ask, wait, nil), http.StatusConflict)
	f.answer(t, ask, f.person, "The release branch.", nil)
	late := peopleAskEvent(t, f.tour, f.issue.Key, ask.ID, "ask.answered")
	ack := func(body map[string]any) *httptest.ResponseRecorder {
		return peopleRequest(t, f.tour, http.MethodPut, f.path+"/workflow/waits/"+wait+"/acknowledgement", f.architect, body)
	}
	wantStatus(t, "refuse a later answer", ack(map[string]any{"answer_event_id": late.ID, "disposition": "received"}), http.StatusConflict)
	wantStatus(t, "reject an unrelated declaration", ack(map[string]any{"deadline_event_id": late.ID, "disposition": "received"}), http.StatusConflict)
	receipt := map[string]any{"deadline_event_id": saved.Declared.ID, "disposition": "received"}
	first := decodeBody[peopleTestWait](t, wantStatus(t, "receive the deadline", ack(receipt), http.StatusOK))
	again := decodeBody[peopleTestWait](t, wantStatus(t, "repeat the deadline receipt", ack(receipt), http.StatusOK))
	if first.ID != wait || first.Answer != nil || first.Acknowledged == nil || again.Acknowledged == nil || first.Acknowledged.ID != again.Acknowledged.ID {
		t.Fatalf("deadline acknowledgement = %+v then %+v", first, again)
	}
}

func TestWorkflowPeopleLeavesDeletedDocumentOutOfStandingApprovals(t *testing.T) {
	f := newPeopleReviewFixture(t)
	document := uploadDocument(t, f.tour.handler, "/api/v1/issues/"+f.issue.Key, "notes.md", "# Notes\n\nA reviewable note.\n").Artifact
	requestApproval(t, f.tour.handler, document.ID)
	reviewDocument(t, f.tour.handler, document.ID, "alice", "approved", "")
	before := readPeopleSnapshot(t, f.tour, f.issue, f.person).People.Approvals
	found := false
	for _, approval := range before {
		found = found || approval.Artifact == document.ID && approval.Review != nil
	}
	if !found {
		t.Fatalf("approval control didn't find %s: %+v", document.ID, before)
	}
	markDeleted(t, f.tour.database, document.ID, 1)
	for _, approval := range readPeopleSnapshot(t, f.tour, f.issue, f.person).People.Approvals {
		if approval.Artifact == document.ID {
			t.Fatalf("deleted document %s is still a standing approval: %+v", document.ID, approval)
		}
	}
}

func TestWorkflowPeopleWaitEventsAreKnownToEventReads(t *testing.T) {
	f := newPeopleReviewFixture(t)
	ask, wait := f.wait(t)
	f.answer(t, ask, f.person, "The release branch.", nil)
	source := peopleAskEvent(t, f.tour, f.issue.Key, ask.ID, "ask.answered")
	wantStatus(t, "acknowledge the answer", peopleRequest(t, f.tour, http.MethodPut,
		f.path+"/workflow/waits/"+wait+"/acknowledgement", f.architect,
		map[string]any{"answer_event_id": source.ID, "disposition": "received"}), http.StatusOK)
	events := "/api/v1/issues/" + f.issue.Key + "/events"
	wantStatus(t, "exclude the two emitted wait events", peopleRequest(t, f.tour, http.MethodGet,
		events+"?exclude_types=workflow.wait.declared,workflow.wait.acknowledged", f.person, nil), http.StatusOK)
}

func TestWorkflowPeopleLeavesListenerAuthorityOnTheDeliveryRoutes(t *testing.T) {
	for _, route := range []string{"role", "successor"} {
		t.Run(route, func(t *testing.T) {
			listener := newRoleRouteListener(t)
			var authorityReads atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasPrefix(r.URL.Path, "/v1/roles/") ||
					(strings.HasPrefix(r.URL.Path, "/v1/sessions/") && strings.HasSuffix(r.URL.Path, "/successors")) {
					authorityReads.Add(1)
				}
				listener.serve(w, r)
			}))
			t.Cleanup(server.Close)
			brokered := newBrokerTokenRigOn(t, testServerOptions{envoyURL: server.URL, relay: route == "successor"})
			issue := createInteractionIssue(t, brokered.handler, brokerTestProject, "Snapshot reply custody", "before")
			rig := &roleRouteReplies{listener: listener, handler: brokered.handler, database: brokered.database, issue: issue.Key}
			const original, receiver, other = "ses_snapshot_original", "ses_snapshot_receiving", "ses_snapshot_other"
			target := "role:workflow-people-review"
			if route == "successor" {
				target = "session:" + original
			}
			message := createIssueMessage(t, rig.handler, issue.Key, map[string]any{
				"body": "Which release carries the fix?", "delivery": "btw", "target": target,
			}, "alice")
			if route == "role" {
				if session, state, _ := rig.messageAttempt(t, message); session != "" || state != "pending" {
					t.Fatalf("the role attempt = %q, %q, want unpinned and pending", session, state)
				}
				listener.claim("workflow-people-review", receiver, true)
			} else {
				if got := settledMessageDelivery(t, rig.database, message.ID, 1); got.SessionID != original || got.State != "sent" {
					t.Fatalf("the direct attempt = %+v, want sent to %s", got, original)
				}
				listener.replaceAs(original, receiver, "named:"+brokerTestProject+":"+brokerTestPerson)
			}
			request := func(session, method, path string, body any) *httptest.ResponseRecorder {
				t.Helper()
				caller := newBrokerCaller(t)
				token := "workflow-people-" + session + "-" + uuid.NewString()
				answer := liveNamedToken(caller.jkt)
				answer.Session = session
				brokered.broker.Says(token, answer)
				return brokered.serve(caller.presenting(t, method, path, token, body))
			}
			path := "/api/v2/issues/" + issue.Key + "/workflow"
			before := authorityReads.Load()
			for _, who := range []string{other, receiver, original} {
				read := wantStatus(t, "read the workflow snapshot", request(who, http.MethodGet, path, nil), http.StatusOK)
				snapshot := decodeBody[peopleSnapshotRead](t, read)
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
			wantStatus(t, "refuse an unrelated delivery reply", reply(other), http.StatusForbidden)
			wantStatus(t, "the existing reply route accepts the rightful session", reply(receiver), http.StatusCreated)
			if after := authorityReads.Load(); after <= before {
				t.Error("the reply control made no listener authority read")
			}
		})
	}
}

func TestWorkflowPeopleUnpinnedIssueRoleNoticeFollowsProvedHolder(t *testing.T) {
	f := newPeopleReviewFixture(t)
	recipient := "role:" + legionRoleTokenOf(f.issue.Key, "architect")
	notice := createIssueMessage(t, f.tour.handler, f.issue.Key, map[string]any{
		"body": "Please check the release candidate.", "target": recipient, "delivery": "btw",
	}, "alice")
	rig := &roleRouteReplies{database: f.tour.database}
	if session, state, _ := rig.messageAttempt(t, notice); session != "" || state != "pending" {
		t.Fatalf("the issue role delivery = %q, %q, want an unpinned pending attempt", session, state)
	}
	see := func(caller tourCaller, want bool) {
		t.Helper()
		snapshot := readPeopleSnapshot(t, f.tour, f.issue, caller).People
		seen := false
		for _, row := range snapshot.Notices {
			seen = seen || row.ID == notice.ID && row.Recipient == recipient
		}
		if seen != want {
			t.Errorf("session %s sees notice %s = %t, want %t", caller.Token, notice.ID, seen, want)
		}
	}
	const nextSession = "ses_snapshot_next_architect"
	next := peopleSession(t, f.tour, f.issue, nextSession)
	see(next, false)
	see(f.architect, true)
	wantStatus(t, "publish the next architect", peopleRequest(t, f.tour, http.MethodPut, f.path+"/role-holder-session-set",
		f.daemon, map[string]any{
			"holders": []issueRoleHolderSetEntry{{Role: "architect", Session: nextSession}},
			"actor":   map[string]string{"kind": "session", "id": legionDaemonSessionOf(f.issue.Key)},
		}), http.StatusOK)
	see(f.architect, false)
	see(next, true)
}

func TestWorkflowSnapshotAskCarriesItsExactCurrentWait(t *testing.T) {
	f := newPeopleReviewFixture(t)
	ask, wait := f.wait(t)
	other := f.open(t)
	opening := peopleAskEvent(t, f.tour, f.issue.Key, ask.ID, "ask.opened")
	f.answer(t, ask, f.person, "Use the release branch.", nil)
	answer := peopleAskEvent(t, f.tour, f.issue.Key, ask.ID, "ask.answered")
	receipt := decodeBody[peopleTestWait](t, wantStatus(t, "acknowledge the answer", peopleRequest(t, f.tour, http.MethodPut,
		f.path+"/workflow/waits/"+wait+"/acknowledgement", f.architect,
		map[string]any{"answer_event_id": answer.ID, "disposition": "received"}), http.StatusOK))

	got := readPeopleSnapshot(t, f.tour, f.issue, f.architect)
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
	f := newPeopleReviewFixture(t)
	const recipient = "ses_snapshot_direct"
	caller := peopleSession(t, f.tour, f.issue, recipient)
	post := func() model.Message {
		t.Helper()
		return createIssueMessage(t, f.tour.handler, f.issue.Key, map[string]any{
			"body": "Release details", "target": "session:" + recipient, "delivery": "btw",
		}, "alice")
	}
	owned, missing := post(), post()
	rig := &roleRouteReplies{database: f.tour.database}
	for _, row := range []model.Message{owned, missing} {
		if session, state, _ := rig.messageAttempt(t, row); session != "" || state != "pending" {
			t.Fatalf("message %s has %q, %q, want unpinned and pending", row.ID, session, state)
		}
	}
	removeMessageIntent(t, rig, missing.ID)
	got := readPeopleSnapshot(t, f.tour, f.issue, caller).People.Notices
	if len(got) != 1 || got[0].ID != owned.ID {
		t.Fatalf("recipient sees %+v, want only the attempt named by its committed intent %s", got, owned.ID)
	}
}

func TestWorkflowPeopleDoesNotAssignAKeptRoleReceiptToTheFormerHolder(t *testing.T) {
	const role, former, current = "moved-workflow-role", "ses_kept_old_holder", "ses_kept_new_holder"
	listener := newRoleRouteListener(t)
	listener.claim(role, former, true)
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			listener.serve(w, r)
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
			WriteJSON(w, http.StatusOK, map[string]any{
				"event_id": "direct-to-former", "recipient": former, "state": "connected",
			})
			return
		}
		if send.Role != role {
			t.Errorf("role send targets %q, want %q", send.Role, role)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		listener.claim(role, current, true)
		WriteJSON(w, http.StatusAccepted, map[string]any{
			"event_id": "kept-for-role", "recipient": former, "holder": current, "kept": true,
			"kept_until": time.Now().Add(time.Hour).UnixMilli(),
		})
	}))
	t.Cleanup(endpoint.Close)
	brokered := newBrokerTokenRigOn(t, testServerOptions{envoyURL: endpoint.URL, relay: true})
	issue := createInteractionIssue(t, brokered.handler, brokerTestProject, "Notice pin on a moved role", "before")
	post := func(target, wantState string) string {
		t.Helper()
		message := createIssueMessage(t, brokered.handler, issue.Key, map[string]any{
			"target": target, "body": "An issue message", "delivery": "btw",
		}, "alice")
		attempt := settledMessageDelivery(t, brokered.database, message.ID, 1)
		if attempt.SessionID != former || attempt.State != "sent" {
			t.Fatalf("attempt = %+v, want sent with its original pin %s", attempt, former)
		}
		var state string
		var receipt int64
		if err := brokered.database.Pool.QueryRow(t.Context(), `
			select state, receipt_event_id from delivery_intents
			where post_kind = 'message' and post_id = $1 and target = $2 and attempt = 1
		`, message.ID, target).Scan(&state, &receipt); err != nil || receipt <= 0 || state != wantState {
			t.Fatalf("delivery of %s intent = %q, receipt %d, err %v, want %s with its exact receipt", message.ID, state, receipt, err, wantState)
		}
		return message.ID
	}
	direct := post("session:"+former, "sent")
	kept := post("role:"+role, "kept")
	caller := newBrokerCaller(t)
	const token = "notice-kept-original-pin"
	answer := liveNamedToken(caller.jkt)
	answer.Session = former
	brokered.broker.Says(token, answer)
	response := brokered.serve(caller.presenting(t, http.MethodGet, "/api/v2/issues/"+issue.Key+"/workflow", token, nil))
	got := decodeBody[peopleSnapshotRead](t, wantStatus(t, "read the workflow snapshot as the former holder", response, http.StatusOK))
	var ids []string
	for _, notice := range got.People.Notices {
		ids = append(ids, notice.ID)
	}
	if !slices.Contains(ids, direct) || slices.Contains(ids, kept) {
		t.Fatalf("former holder saw %v, want its committed direct notice %s and no role-kept notice %s", ids, direct, kept)
	}
}
