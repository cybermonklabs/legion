package api

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func inboxFor(t *testing.T, handler http.Handler, login, filter string) []inboxAsk {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox?assignee="+filter, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s's inbox (?assignee=%s): status=%d body=%s", login, filter, response.Code, response.Body.String())
	}
	return decodeBody[[]inboxAsk](t, response)
}

func inboxRowsOf(rows []inboxAsk, askID string) int {
	listed := 0
	for _, row := range rows {
		if row.ID == askID {
			listed++
		}
	}
	return listed
}

func authorOpenAsks(t *testing.T, handler http.Handler, sessionID string) map[string]askroutes.OpenAsk {
	t.Helper()
	response := sessionRequest(t, handler, http.MethodGet, "/api/v1/asks/open?author_session="+sessionID, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("read the author's open asks: status=%d body=%s", response.Code, response.Body.String())
	}
	rows := map[string]askroutes.OpenAsk{}
	for _, ask := range decodeBody[askroutes.OpenAsksResponse](t, response).Asks {
		rows[ask.ID] = ask
	}
	return rows
}

func specIssue(t *testing.T, handler http.Handler, project, title, spec string) model.Issue {
	t.Helper()
	response := agentRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "spec": spec, "actor": sessionActor(),
	}, "agent-token")
	if response.Code != http.StatusCreated {
		t.Fatalf("create %s: status=%d body=%s", title, response.Code, response.Body.String())
	}
	return unassignIssue(t, handler, decodeBody[model.Issue](t, response).Key)
}

func blockAskOf(t *testing.T, handler http.Handler, artifactID, blockID string) string {
	t.Helper()
	for _, row := range inboxFor(t, handler, "alice", "") {
		if row.BlockID != nil && *row.BlockID == blockID &&
			row.BlockArtifact != nil && row.BlockArtifact.ID == artifactID {
			return row.ID
		}
	}
	t.Fatalf("no ask stands for the %q block of %s", blockID, artifactID)
	return ""
}

func personTheInboxNames(t *testing.T, handler http.Handler, askID string) string {
	t.Helper()
	for _, row := range inboxFor(t, handler, "alice", "") {
		if row.ID == askID {
			return row.WaitingOnPerson
		}
	}
	t.Fatalf("the inbox does not list %s", askID)
	return ""
}

func personOneAskReadNames(t *testing.T, handler http.Handler, askID string) string {
	t.Helper()
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read ask %s: status=%d body=%s", askID, read.Code, read.Body.String())
	}
	return decodeBody[struct {
		Ask model.Ask `json:"ask"`
	}](t, read).Ask.WaitingOnPerson
}

func personAnAskListNames(t *testing.T, handler http.Handler, target, askID string) string {
	t.Helper()
	listed := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", target, listed.Code, listed.Body.String())
	}
	for _, ask := range decodeBody[[]model.Ask](t, listed) {
		if ask.ID == askID {
			return ask.WaitingOnPerson
		}
	}
	t.Fatalf("%s does not list %s", target, askID)
	return ""
}

func personTheDecisionsReadNames(t *testing.T, handler http.Handler, issueKey, askID string) string {
	t.Helper()
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issueKey+"/decisions", nil, "alice")
	if read.Code != http.StatusOK {
		t.Fatalf("read %s's decisions: status=%d body=%s", issueKey, read.Code, read.Body.String())
	}
	for _, question := range decodeBody[struct {
		OpenQuestions []model.Ask `json:"open_questions"`
	}](t, read).OpenQuestions {
		if question.ID == askID {
			return question.WaitingOnPerson
		}
	}
	t.Fatalf("the decisions read of %s does not hold %s", issueKey, askID)
	return ""
}

// If this test fails because it is brittle, delete it.
func TestOneExpressionDecidesWhoWaits(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	const author = "session-0123456789abcdef"
	bobsIssue := createInteractionIssue(t, handler, "WAITS", "Bob's issue", "A spec")
	if moved := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+bobsIssue.Key,
		map[string]any{"assignee": "bob"}, "alice"); moved.Code != http.StatusOK {
		t.Fatalf("assign %s to bob: status=%d body=%s", bobsIssue.Key, moved.Code, moved.Body.String())
	}
	createIssue := func(title string, body map[string]any) string {
		t.Helper()
		body["project"], body["title"] = "WAITS", title
		var response *httptest.ResponseRecorder
		if body["actor"] != nil {
			response = agentRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "agent-token")
		} else {
			response = dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", body, "alice")
		}
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", title, response.Code, response.Body.String())
		}
		return decodeBody[model.Issue](t, response).Key
	}
	alicesIssue := createIssue("Alice's issue", map[string]any{"assignee": "alice"})
	nobodysIssue := createIssue("Nobody's issue", map[string]any{"actor": sessionActor()})
	unassignIssue(t, handler, nobodysIssue)
	mixedCaseIssue := createIssue("Alice's issue, written loudly", map[string]any{"assignee": "  ALICE  "})
	document := createProjectDocument(t, handler, "WAITS", "Design notes", "# Design notes\n")

	writeInThread := func(owner, askID string) {
		t.Helper()
		for _, reply := range []struct {
			body  map[string]any
			login string
		}{
			{body: map[string]any{"body": "Could you clarify?", "ask_id": askID}, login: "alice"},
			{body: map[string]any{"body": "Here is the clarification.", "ask_id": askID, "actor": sessionActor()}},
		} {
			var response *httptest.ResponseRecorder
			if reply.login == "" {
				response = sessionRequest(t, handler, http.MethodPost, owner+"/comments", reply.body)
			} else {
				response = dispatchRequest(t, handler, http.MethodPost, owner+"/comments", reply.body, reply.login)
			}
			if response.Code != http.StatusCreated {
				t.Fatalf("reply in the thread of %s: status=%d body=%s", askID, response.Code, response.Body.String())
			}
		}
	}

	handedToAlice := createIssueAsk(t, handler, bobsIssue.Key, "Handed to alice")
	handAskOn(t, handler, handedToAlice, "alice", "bob")
	nobodyHandedOn := createIssueAsk(t, handler, bobsIssue.Key, "Nobody handed it on")
	handedAway := createIssueAsk(t, handler, alicesIssue, "Handed away from alice")
	writeInThread("/api/v1/issues/"+alicesIssue, handedAway)
	handAskOn(t, handler, handedAway, "bob", "alice")
	onNobodysIssue := createIssueAsk(t, handler, nobodysIssue, "On nobody's issue")
	mixedCase := createIssueAsk(t, handler, mixedCaseIssue, "On the loudly assigned issue")
	writeInThread("/api/v1/issues/"+mixedCaseIssue, mixedCase)
	documentAsk := createSnoozeAsk(t, handler, "/api/v1/artifacts/"+document.ID+"/asks", "Handed to alice on a document")
	writeInThread("/api/v1/artifacts/"+document.ID, documentAsk)
	handAskOn(t, handler, documentAsk, "alice", "alice")
	documentUnhanded := createSnoozeAsk(t, handler, "/api/v1/artifacts/"+document.ID+"/asks", "On a document without an explicit recipient")
	handedToTheDefault := createIssueAsk(t, handler, nobodysIssue, "Handed to the project's own default")
	if moved := handAskOn(t, handler, handedToTheDefault, "alice", "bob"); moved.AskedOf == nil || *moved.AskedOf != "alice" {
		t.Fatalf("handing a question to the person its project defaults to stored %v, want alice stored",
			moved.AskedOf)
	}
	decisionsIssue := specIssue(t, handler, "WAITS", "Nobody's decisions",
		"Context\n\n:::ask{#chain urgency=\"med\" multiple=\"false\"}\nWhich chain decides?\n:::\n")
	awaitIndexedAskBlock(t, handler, decisionsIssue.PrimaryArtifactID, "chain", "Which chain decides?")
	blockQuestion := blockAskOf(t, handler, decisionsIssue.PrimaryArtifactID, "chain")
	writeInThread("/api/v1/issues/"+decisionsIssue.Key, blockQuestion)

	t.Run("a handed-on ask is the person's it was handed to", func(t *testing.T) {
		alices, bobs := inboxFor(t, handler, "alice", "me"), inboxFor(t, handler, "bob", "me")
		if inboxRowsOf(alices, handedToAlice) != 1 || inboxRowsOf(bobs, handedToAlice) != 0 {
			t.Fatalf("the ask handed to alice is in alice's inbox %d times and bob's %d, want once and never",
				inboxRowsOf(alices, handedToAlice), inboxRowsOf(bobs, handedToAlice))
		}
		if inboxRowsOf(bobs, nobodyHandedOn) != 1 || inboxRowsOf(alices, nobodyHandedOn) != 0 {
			t.Fatalf("the ask nobody handed on is in bob's inbox %d times and alice's %d, want once and never",
				inboxRowsOf(bobs, nobodyHandedOn), inboxRowsOf(alices, nobodyHandedOn))
		}
		if row := readInboxRow(t, handler, handedToAlice); row.ID != handedToAlice {
			t.Fatalf("alice's unfiltered inbox row = %#v, want the ask handed to her", row)
		}
	})

	t.Run("an ask handed away leaves the inbox and enters the replies list", func(t *testing.T) {
		alices := inboxFor(t, handler, "alice", "me")
		if inboxRowsOf(alices, handedAway) != 0 {
			t.Fatalf("the ask alice handed away is still in her inbox %d times, want never", inboxRowsOf(alices, handedAway))
		}
		if inboxRowsOf(inboxFor(t, handler, "bob", "me"), handedAway) != 1 {
			t.Fatalf("the ask alice handed to bob is not in bob's inbox")
		}
		if !listsThread(getMyReplies(t, handler, "alice", ""), handedAway) {
			t.Fatalf("alice's replies do not hold the ask she handed away: %#v", getMyReplies(t, handler, "alice", "").Rows)
		}
	})

	t.Run("a handed-on document ask is an inbox row and not a reply row", func(t *testing.T) {
		if listed := inboxRowsOf(inboxFor(t, handler, "alice", "me"), documentAsk); listed != 1 {
			t.Fatalf("the document ask handed to alice is in her inbox %d times, want once", listed)
		}
		if page := getMyReplies(t, handler, "alice", ""); listsThread(page, documentAsk) {
			t.Fatalf("the document ask handed to alice is in her replies too: %#v", page.Rows)
		}
	})

	t.Run("an assignee written in mixed case is still excluded from the replies list", func(t *testing.T) {
		if listed := inboxRowsOf(inboxFor(t, handler, "alice", "me"), mixedCase); listed != 1 {
			t.Fatalf("the ask on the loudly assigned issue is in alice's inbox %d times, want once", listed)
		}
		if page := getMyReplies(t, handler, "alice", ""); listsThread(page, mixedCase) {
			t.Fatalf("the ask on the loudly assigned issue is in alice's replies too: %#v", page.Rows)
		}
	})

	t.Run("the unassigned filter answers nothing, since every question reaches a person", func(t *testing.T) {
		if rows := inboxFor(t, handler, "alice", "unassigned"); len(rows) != 0 {
			t.Fatalf("the unassigned read holds %d rows, want none: %#v", len(rows), rows)
		}
		mine := inboxFor(t, handler, "alice", "me")
		for _, standing := range []struct {
			ask  string
			name string
		}{
			{onNobodysIssue, "the question on the issue nobody holds"},
			{documentUnhanded, "the question on a project document nobody was handed"},
		} {
			if listed := inboxRowsOf(mine, standing.ask); listed != 1 {
				t.Fatalf("%s is in alice's inbox %d times, want once: WAITS defaults to her",
					standing.name, listed)
			}
		}
	})

	t.Run("each row carries the person the server resolved", func(t *testing.T) {
		waiting := map[string]string{
			handedToAlice:      "alice",
			nobodyHandedOn:     "bob",
			handedAway:         "bob",
			mixedCase:          "alice",
			documentAsk:        "alice",
			onNobodysIssue:     "alice",
			documentUnhanded:   "alice",
			handedToTheDefault: "alice",
		}
		rows := map[string]inboxAsk{}
		for _, row := range inboxFor(t, handler, "alice", "") {
			rows[row.ID] = row
		}
		authors := authorOpenAsks(t, handler, author)
		ctx, now := testwait.Context(t), time.Now()
		pairs, err := WaitingPairs(ctx, database.Pool, []string{"alice", "bob"}, now)
		if err != nil {
			t.Fatalf("read the sender's waiting pairs: %v", err)
		}
		sender := make(map[string]string, len(pairs))
		for _, pair := range pairs {
			sender[pair.AskID] = pair.Login
		}
		for askID, person := range waiting {
			row, listed := rows[askID]
			if !listed || row.WaitingOnPerson != person {
				t.Fatalf("the inbox row of %s says it waits on %q (listed=%t), want %q",
					askID, row.WaitingOnPerson, listed, person)
			}
			if got := authors[askID]; got.WaitingOnPerson != person {
				t.Fatalf("the author's read of %s says it waits on %q, want %q", askID, got.WaitingOnPerson, person)
			}
			want := person
			if row.WaitingOn != "human" {
				want = ""
			}
			if got := sender[askID]; got != want {
				t.Errorf("the sender's read of %s gives %q, want %q", askID, got, want)
			}
			got, err := AskWaitsOn(ctx, database.Pool, askID, person, now)
			if err != nil || got != (want != "") {
				t.Errorf("the sender's recheck of %s for %s = %t, %v; want %t, nil", askID, person, got, err, want != "")
			}
		}
		for _, row := range rows {
			if row.WaitingOnPerson == "" {
				t.Fatalf("the inbox row of %s waits on nobody; every question reaches a person", row.ID)
			}
		}
		listed := listOpenAsks(t, handler, author, "")
		if listed.Count != len(authors) {
			t.Fatalf("the author's read lists %d asks, want the %d the person read answered", listed.Count, len(authors))
		}
		for _, ask := range listed.Asks {
			if _, known := authors[ask.ID]; !known {
				t.Fatalf("the author's read lists %s, which the read beside it did not", ask.ID)
			}
		}
	})

	t.Run("every read names the person the project defaults to", func(t *testing.T) {
		for read, named := range map[string]string{
			"the Inbox read":              personTheInboxNames(t, handler, blockQuestion),
			"the author's open questions": authorOpenAsks(t, handler, author)[blockQuestion].WaitingOnPerson,
			"the single ask read":         personOneAskReadNames(t, handler, blockQuestion),
			"the issue's ask list":        personAnAskListNames(t, handler, "/api/v1/issues/"+decisionsIssue.Key+"/asks", blockQuestion),
			"the decisions read":          personTheDecisionsReadNames(t, handler, decisionsIssue.Key, blockQuestion),
			"the document's ask list": personAnAskListNames(t, handler,
				"/api/v1/artifacts/"+document.ID+"/asks", documentUnhanded),
		} {
			if named != "alice" {
				t.Fatalf("%s says the question waits on %q, want alice, the default of its project", read, named)
			}
		}
		if page := getMyReplies(t, handler, "alice", ""); listsThread(page, blockQuestion) {
			t.Fatalf("the question WAITS defaults to alice is in her replies too: %#v", page.Rows)
		}
		if moved := handAskOn(t, handler, blockQuestion, "bob", "alice"); moved.WaitingOnPerson != "bob" {
			t.Fatalf("the hand-on route says the question waits on %q, want bob", moved.WaitingOnPerson)
		}
		if page := getMyReplies(t, handler, "alice", ""); !listsThread(page, blockQuestion) {
			t.Fatalf("the question alice handed to bob is not back in her replies: %#v", page.Rows)
		}
	})

	t.Run("an assignee written onto the issue moves the questions standing on it", func(t *testing.T) {
		if moved := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+nobodysIssue,
			map[string]any{"assignee": "bob"}, "alice"); moved.Code != http.StatusOK {
			t.Fatalf("assign %s to bob: status=%d body=%s", nobodysIssue, moved.Code, moved.Body.String())
		}
		if named := personTheInboxNames(t, handler, onNobodysIssue); named != "bob" {
			t.Fatalf("the question on the issue bob now holds waits on %q, want bob", named)
		}
		if named := personTheInboxNames(t, handler, handedToTheDefault); named != "alice" {
			t.Fatalf("the question handed to alice waits on %q once its issue moved to bob, want alice", named)
		}
	})

	t.Run("a question handed on keeps its person when the project's default moves", func(t *testing.T) {
		if moved := dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/WAITS/default-assignee",
			map[string]any{"assignee": "bob"}, "alice"); moved.Code != http.StatusOK {
			t.Fatalf("move WAITS's default to bob: status=%d body=%s", moved.Code, moved.Body.String())
		}
		if named := personTheInboxNames(t, handler, documentUnhanded); named != "bob" {
			t.Fatalf("the document question without an explicit recipient waits on %q, want WAITS's new default bob", named)
		}
		if named := personTheInboxNames(t, handler, documentAsk); named != "alice" {
			t.Fatalf("the document question handed to alice waits on %q once the default moved, want alice", named)
		}
	})
}
