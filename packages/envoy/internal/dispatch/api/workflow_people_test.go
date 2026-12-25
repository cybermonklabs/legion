package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type peopleSnapshotRead struct {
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
