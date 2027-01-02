//go:build testhooks

package inbox_test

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

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type inboxPlaces struct {
	project, issue, document, ask, thread, message, session, colleague string
}

type inboxRequest struct {
	method, path string
	body         map[string]any
}

func (rig seenRig) places(t *testing.T, project, session, colleague string) inboxPlaces {
	t.Helper()
	word := seenWords[project]
	places := inboxPlaces{
		project: project, issue: rig.issue(t, project), document: rig.document(t, project), session: session, colleague: colleague,
	}
	comments := "/api/v1/issues/" + places.issue + "/comments"
	places.ask = apitest.CreateAnswerListAsk(t, rig.handler, places.issue, "Who lights the "+word+"?").ID
	rig.comments(t, comments, word, map[string]any{"ask_id": places.ask})
	places.thread = rig.comments(t, comments, word, map[string]any{})
	apitest.CreateThreadComment(t, rig.handler, places.issue, map[string]any{
		"body": "The " + word + " is for a colleague.", "reply_to": places.thread, "mentions": []map[string]string{{"target": "person:" + colleague}},
	}, "alice")
	rig.comments(t, "/api/v1/artifacts/"+places.document+"/comments", word, map[string]any{})
	rig.issueMessage(t, places.issue, word)
	rig.dismiss(t, "a message on an issue", rig.issueMessage(t, places.issue, word))
	places.message = rig.directTo(t, session, word, serviceToken)
	apitest.RequestApproval(t, rig.handler, places.document)
	for _, waitsOn := range []string{seenReader, colleague} {
		handed := apitest.CreateAnswerListAsk(t, rig.handler, places.issue, "Who carries the "+word+" to "+waitsOn+"?").ID
		apitest.WantStatus(t, "hand an ask to "+waitsOn,
			apitest.DispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/asks/"+handed, map[string]any{"asked_of": waitsOn}, "alice"), http.StatusOK)
	}
	testserver.AwaitSettledDocuments(t, rig.database)
	return places
}

func inboxJSON(t *testing.T, body string, dropped ...string) string {
	t.Helper()
	var decoded any
	if err := json.Unmarshal([]byte(body), &decoded); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	var drop func(value any)
	drop = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			for _, name := range dropped {
				delete(value, name)
			}
			for _, name := range []string{"as_of", "pinned_at", "read_at"} {
				if value[name] != nil {
					value[name] = "at some time"
				}
			}
			for _, member := range value {
				drop(member)
			}
		case []any:
			for _, item := range value {
				drop(item)
			}
		}
	}
	drop(decoded)
	encoded, err := json.MarshalIndent(decoded, "", " ")
	if err != nil {
		t.Fatalf("encode %s: %v", body, err)
	}
	return string(encoded)
}

func (rig seenRig) dismissal(t *testing.T, root string) map[string]any {
	t.Helper()
	reply := rig.replyTo(t, root)
	return map[string]any{"dismissed": true, "newest_reply": reply, "unread_replies": []string{reply}}
}

// TestALimitedMemberUsesTheInboxOfTheProjectsTheySee holds the routes of the Inbox to one answer in each state of row
// security: a limited member reads what a full member reads of the one project that they see, without what a limited
// member never gets, and a thing of another project answers them as a thing that doesn't exist. Their marks reach the
// threads of that project and none of another. An agent that only their own token used keeps its title.
func TestALimitedMemberUsesTheInboxOfTheProjectsTheySee(t *testing.T) {
	t.Parallel()
	const (
		ownSession, namedSession, askingSession = "s3", "s5", "s6"
		colleague, stranger                     = "carol@example.com", "erin@example.com"
		ownTitle, namedTitle, colleaguesTitle   = "Lamplighter of the reader", "Lamplighter of a token", "Lamplighter of a colleague"
	)
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := newSeenRigOn(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	apitest.CreateTestProject(t, rig.handler, seenSecondProject)
	for _, person := range []string{seenReader, colleague, stranger} {
		testserver.SeedMember(t, rig.database, rig.deps, person, "full", "")
	}
	apitest.SeedExec(t, rig.database, "the agents", `
		insert into agent_sessions (id, person, target_project_keys) values ('s1', 'carol', $1), ($4, $2, $1), ($5, $2, $1), ('s4', 'alice', $3)
		on conflict (id) do update set person = excluded.person, target_project_keys = excluded.target_project_keys`,
		[]string{countsPublicProject}, seenReader, []string{seenSecondProject}, ownSession, namedSession)
	apitest.SeedExec(t, rig.database, "the reader's agent in the second project", `
		insert into agent_sessions (id, person, project_key, placed_by_broker, target_project_keys) values ($1, $2, $3::text, true, array[$3::text])`,
		askingSession, seenReader, seenSecondProject)
	apitest.SeedExec(t, rig.database, "the sign-ins", `insert into session_owners (session_id, login) values ($1, $3), ($2, $3), ('s4', 'alice')`,
		ownSession, askingSession, seenReader)
	apitest.SeedExec(t, rig.database, "the titles", `insert into session_titles (session_id, title, titled_at) values ('s1', $1, now()), ($2, $3, now()), ($4, $5, now())`,
		colleaguesTitle, ownSession, ownTitle, namedSession, namedTitle)

	seen := rig.places(t, countsPublicProject, seenSessions[countsPublicProject], colleague)
	rig.directTo(t, ownSession, seenWords[countsPublicProject], serviceToken)
	rig.directTo(t, namedSession, seenWords[countsPublicProject], apitest.MintListingToken(t, rig.handler, seenReader, "the reader's", []string{countsPublicProject}))
	apitest.CreateTestPriority(t, rig.handler, map[string]any{"id": "light-the-street", "title": "Light the street", "owner": "alice"}, "alice")
	apitest.WantStatus(t, "give the issue a priority", apitest.DispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+seen.issue, map[string]any{
		"advances": []string{"light-the-street"}, "advances_revision": apitest.ReadIssue(t, rig.handler, seen.issue, "alice").AdvancesRevision,
	}, "alice"), http.StatusOK)

	instant := func() string { return time.Now().UTC().Format(time.RFC3339Nano) }
	hourAgo, tomorrow := time.Now().Add(-time.Hour).UTC().Format(time.RFC3339), time.Now().Add(24*time.Hour).UTC().Format(time.RFC3339)
	bulkMarks := func(at inboxPlaces, through string) []inboxRequest {
		return []inboxRequest{
			{http.MethodPost, "/api/v1/me/inbox/read", map[string]any{"read_through": through, "issue": at.issue}},
			{http.MethodPost, "/api/v1/me/inbox/read-by-type", map[string]any{"read_through": through, "type": []string{"comment"}, "project": []string{at.project}}},
			{http.MethodPost, "/api/v1/me/inbox/dismiss", map[string]any{"dismiss_through": through, "issue": at.issue}},
			{http.MethodPost, "/api/v1/me/inbox/dismiss-by-type", map[string]any{"dismiss_through": through, "type": []string{"comment"}, "project": []string{at.project}}},
		}
	}
	onPlaces := func(at inboxPlaces, through string) []inboxRequest {
		return append(bulkMarks(at, through), []inboxRequest{
			{http.MethodPut, "/api/v1/me/issues/" + at.issue + "/state", map[string]any{"pinned": true}},
			{http.MethodPut, "/api/v1/me/documents/" + at.document + "/read", map[string]any{"version": 1}},
			{http.MethodPut, "/api/v1/me/threads/" + at.thread + "/read", map[string]any{"read_through": through}},
			{http.MethodPut, "/api/v1/me/agents/" + at.session + "/state", map[string]any{"pinned": at.session == seen.session}},
			{http.MethodPatch, "/api/v2/me/marks/ask/" + at.ask, map[string]any{"snoozed_until": tomorrow}},
			{http.MethodGet, "/api/v1/me/documents/" + at.document + "/read", nil},
			{http.MethodGet, "/api/v1/projects/" + at.project + "/asks/waiting-count", nil},
			{http.MethodGet, "/api/v2/projects/" + at.project + "/asks/waiting-count", nil},
			{http.MethodGet, "/api/v1/inbox?assignee=" + at.colleague, nil},
			{http.MethodGet, "/api/v2/me/inbox?waiting_on=" + at.colleague, nil},
			{http.MethodGet, "/api/v2/me/inbox?waiting_on=" + strings.ToUpper(at.colleague), nil},
			{http.MethodGet, "/api/v2/me/inbox?issue=" + at.issue, nil},
			{http.MethodGet, "/api/v1/me/replies?kind=reply,agent&state=inbox&issue=" + at.issue, nil},
		}...)
	}
	counts := []inboxRequest{
		{http.MethodGet, "/api/v2/me/inbox?shape=counts", nil},
		{http.MethodGet, "/api/v1/me/state", nil},
		{http.MethodGet, "/api/v1/me/agents/state", nil},
		{http.MethodGet, "/api/v1/me/asks/by-session", nil},
		{http.MethodGet, "/api/v2/me/asks/by-session", nil},
		{http.MethodGet, "/api/v2/me/inbox?waiting_on=anyone&as_of=" + time.Now().UTC().Format(time.RFC3339Nano), nil},
	}
	lists := []inboxRequest{
		{http.MethodGet, "/api/v1/inbox", nil},
		{http.MethodGet, "/api/v2/me/inbox?waiting_on=anyone", nil},
		{http.MethodGet, "/api/v1/me/replies?kind=reply,agent&state=inbox", nil},
		{http.MethodGet, "/api/v1/me/replies?kind=reply,agent&state=unread", nil},
		{http.MethodGet, "/api/v1/me/replies?kind=reply,agent&state=dismissed", nil},
	}
	moved := []string{
		"GET /api/v1/me/state", "GET /api/v1/me/asks/by-session", "GET /api/v2/me/asks/by-session",
		"PUT /api/v1/me/documents/" + seen.document + "/read", "GET /api/v1/me/documents/" + seen.document + "/read",
		"GET /api/v1/projects/" + seen.project + "/asks/waiting-count", "GET /api/v2/projects/" + seen.project + "/asks/waiting-count",
	}
	send := func(request inboxRequest) *httptest.ResponseRecorder {
		t.Helper()
		var body any
		if request.body != nil {
			body = request.body
		}
		return apitest.DispatchRequest(t, rig.handler, request.method, request.path, body, seenReader)
	}
	answerOf := func(response *httptest.ResponseRecorder, dropped ...string) string {
		t.Helper()
		if response.Code == http.StatusNoContent {
			return ""
		}
		return inboxJSON(t, response.Body.String(), append(dropped, "event_ids")...)
	}

	requests := slices.Concat(onPlaces(seen, hourAgo), counts, lists)
	firstList := len(requests) - len(lists)
	for _, request := range requests {
		if response := send(request); response.Code >= http.StatusBadRequest {
			t.Fatalf("a full member's %s %s: %d %s", request.method, request.path, response.Code, response.Body)
		}
	}
	wanted, titled, ranked := make([]string, len(requests)), false, false
	for index, request := range requests {
		response := send(request)
		whole := answerOf(response, "priority_rank")
		if index >= firstList && !strings.Contains(whole, seenWords[countsPublicProject]) {
			t.Fatalf("a full member's %s lists nothing of %s: %s", request.path, countsPublicProject, whole)
		}
		ranked = ranked || strings.Contains(response.Body.String(), `"priority_rank":`)
		titled = titled || strings.Contains(whole, colleaguesTitle) && strings.Contains(whole, ownTitle) && strings.Contains(whole, namedTitle)
		wanted[index] = strings.ReplaceAll(whole, colleaguesTitle, seen.session)
	}
	if !titled || !ranked {
		t.Fatalf("a full member's lists give the titles of all three agents: %t, and the rank of a priority: %t; want both", titled, ranked)
	}

	second := rig.places(t, seenSecondProject, "s4", stranger)
	private := rig.places(t, countsPrivateProject, seenSessions[countsPrivateProject], stranger)
	begun := rig.agentAsks(t, askingSession, seenSecondProject, seen.session, seenWords[seenSecondProject])
	var begunIn string
	if err := rig.database.Pool.QueryRow(t.Context(), `select project_key from comments where id = $1`, begun).Scan(&begunIn); err != nil || begunIn != seenSecondProject {
		t.Fatalf("the conversation that %s began stands in %q (%v), want %s", askingSession, begunIn, err, seenSecondProject)
	}
	if answer := answerOf(send(inboxRequest{http.MethodGet, "/api/v1/me/replies?kind=agent&state=inbox", nil})); !strings.Contains(answer, begun) {
		t.Fatalf("a full member's list leaves out the conversation that %s began: %s", askingSession, answer)
	}
	now := instant()
	makeInboxFixtureProjectPrivate(t, rig.database, rig.deps)
	missing := inboxPlaces{
		project: "NOSUCH", issue: "NOSUCH-1", document: uuid.NewString(), ask: uuid.NewString(), thread: uuid.NewString(),
		session: "s9", colleague: "nobody@example.com",
	}

	limit := func() {
		testserver.SeedMember(t, rig.database, rig.deps, seenReader, "restricted", countsPublicProject)
	}
	testserver.InEachRowSecurityState(t, rig.database, &roles, limit, func(state testserver.RowSecurityState) {
		for index, request := range requests {
			name := request.method + " " + request.path
			var response *httptest.ResponseRecorder
			if slices.Contains(moved, name) {
				state.RequireRole(t, name, func() { response = send(request) })
			} else {
				response = send(request)
			}
			answer := answerOf(response)
			if strings.Contains(answer, seenWords[countsPrivateProject]) {
				t.Errorf("while %s, %s tells of %s: %s", state.Name, name, countsPrivateProject, answer)
			}
			if !state.Policies {
				if index >= firstList && !strings.Contains(answer, seenWords[seenSecondProject]) {
					t.Errorf("while %s, %s leaves out %s: %s", state.Name, name, seenSecondProject, answer)
				}
				continue
			}
			if answer != wanted[index] {
				t.Errorf("while %s, %s answers %d\n%s\nwant\n%s", state.Name, name, response.Code, answer, wanted[index])
			}
		}
		if !state.Policies {
			return
		}
		gone := onPlaces(missing, now)
		for _, hidden := range []inboxPlaces{second, private} {
			asMissing := strings.NewReplacer(hidden.issue, missing.issue, hidden.document, missing.document, hidden.ask, missing.ask, hidden.thread, missing.thread,
				`"`+hidden.session+`"`, `"`+missing.session+`"`, hidden.project, missing.project, hidden.colleague, missing.colleague)
			for index, request := range onPlaces(hidden, now) {
				response, want := send(request), send(gone[index])
				if got := asMissing.Replace(answerOf(response)); response.Code != want.Code || got != answerOf(want) {
					t.Errorf("while %s, %s %s answers %d %s, want what a missing one answers, %d %s",
						state.Name, request.method, request.path, response.Code, got, want.Code, want.Body)
				}
			}
		}
		for _, mark := range []struct {
			kind, id string
			body     map[string]any
		}{
			{"thread", second.thread, map[string]any{"read_through": now}},
			{"thread", private.thread, map[string]any{"read_through": now}},
			{"message", second.message, rig.dismissal(t, second.message)},
			{"message", private.message, rig.dismissal(t, private.message)},
			{"thread", begun, map[string]any{"read_through": now}},
			{"message", begun, rig.dismissal(t, begun)},
		} {
			path := "/api/v2/me/marks/" + mark.kind + "/"
			response, want := send(inboxRequest{http.MethodPatch, path + mark.id, mark.body}), send(inboxRequest{http.MethodPatch, path + missing.thread, mark.body})
			if got := strings.ReplaceAll(answerOf(response), mark.id, missing.thread); want.Code != http.StatusNotFound || response.Code != want.Code || got != answerOf(want) {
				t.Errorf("while %s, PATCH %s%s answers %d %s, want the 404 of a missing one, %d %s", state.Name, path, mark.id, response.Code, got, want.Code, want.Body)
			}
		}
		for _, waitingOn := range []string{"Me", "Anyone", "%20anyone", "nobody", "Unassigned"} {
			if response := send(inboxRequest{http.MethodGet, "/api/v2/me/inbox?waiting_on=" + waitingOn, nil}); response.Code != http.StatusBadRequest {
				t.Errorf("while %s, waiting_on=%s answers %d %s, want 400", state.Name, waitingOn, response.Code, response.Body)
			}
		}
	})

	for index := range bulkMarks(seen, "") {
		apitest.CreateThreadComment(t, rig.handler, seen.issue, map[string]any{
			"body": "The " + seenWords[seen.project] + " is for the reader.", "mentions": []map[string]string{{"target": "person:" + seenReader}},
		}, "alice")
		request := bulkMarks(seen, instant())[index]
		if answer := answerOf(send(request)); strings.Contains(answer, `": 0`) {
			t.Errorf("a limited member's %s with %v marks no thread of a project that they see: %s", request.path, request.body, answer)
		}
	}
	testserver.SeedMember(t, rig.database, rig.deps, seenReader, "full", countsPrivateProject)
	for _, hidden := range []inboxPlaces{second, private} {
		if answer := answerOf(send(inboxRequest{http.MethodGet, "/api/v1/me/replies?kind=reply&state=unread&issue=" + hidden.issue, nil})); !strings.Contains(answer, hidden.thread) {
			t.Errorf("the marks of a limited member reached a thread of %s: %s", hidden.project, answer)
		}
		if answer := answerOf(send(bulkMarks(hidden, now)[0])); strings.Contains(answer, `": 0`) {
			t.Errorf("the mark that a limited member sent for %s marks no thread of it for a full member either: %s", hidden.project, answer)
		}
	}
	rig.revoke(t)
	limit()

	shown := map[int]string{}
	for index, request := range requests {
		if slices.Contains(moved, request.method+" "+request.path) {
			shown[index] = answerOf(send(request))
		}
	}
	for _, table := range []string{"user_issue_state", "user_document_reads", "asks"} {
		storetest.HideFromRequests(t, rig.database, table, "true")
	}
	for index, before := range shown {
		if answer := answerOf(send(requests[index])); answer == before {
			t.Errorf("%s %s answers %s, though its rows are hidden from the role of requests", requests[index].method, requests[index].path, answer)
		}
	}
}
