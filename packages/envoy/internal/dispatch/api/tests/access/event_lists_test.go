//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type plantedEvent struct {
	name, project, issue, document string
	kind                           string
	actor, payload                 map[string]any
	id                             int64
	seq                            int
}

func plantEvents(t *testing.T, f *testserver.SightFixture, events []plantedEvent) {
	t.Helper()
	person := map[string]any{"kind": "user", "id": "alice"}
	for index := range events {
		event := &events[index]
		if event.actor == nil {
			event.actor = person
		}
		if event.project+event.issue+event.document != "" {
			event.seq = 1000 + index
		}
		actor, _ := json.Marshal(event.actor)
		payload, _ := json.Marshal(event.payload)
		if err := f.Rig.Database.Pool.QueryRow(t.Context(), `insert into events (project_key, issue_key, artifact_id, seq, type, actor, payload, notify)
			values (nullif($1, ''), nullif($2, ''), nullif($3, '')::uuid, $4, $5, $6::text::jsonb, $7::text::jsonb, false) returning id`,
			event.project, event.issue, event.document, event.seq, event.kind, string(actor), string(payload)).Scan(&event.id); err != nil {
			t.Fatalf("plant %s: %v", event.name, err)
		}
	}
	testserver.SettleServed(t, f.Rig.Served)
}

type eventReader struct {
	name    string
	request func(path string) *http.Request
}

func personReader(t *testing.T, login string) eventReader {
	return eventReader{name: login, request: func(path string) *http.Request {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		for name, values := range apitest.AsUser(login) {
			request.Header[name] = values
		}
		return request
	}}
}

func agentReader(t *testing.T, f *testserver.SightFixture, login, project string) eventReader {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	token := "an agent of " + login + " on " + project
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Session, answer.Person, answer.Projects = uuid.NewString(), login, []string{project}
	f.Rig.Broker.Says(token, answer)
	return eventReader{name: token, request: func(path string) *http.Request {
		return caller.Presenting(t, http.MethodGet, path, token, nil)
	}}
}

func readEventList(t *testing.T, f *testserver.SightFixture, path string, reader eventReader, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	request := reader.request(path)
	for name, values := range header {
		request.Header[name] = values
	}
	response := httptest.NewRecorder()
	f.Rig.Handler.ServeHTTP(response, request)
	return response
}

func eventItems(t *testing.T, path string, response *httptest.ResponseRecorder) []json.RawMessage {
	t.Helper()
	if strings.HasPrefix(path, "/api/v1/") {
		return apitest.DecodeBody[[]json.RawMessage](t, response)
	}
	return apitest.DecodeBody[struct {
		Items []json.RawMessage `json:"items"`
	}](t, response).Items
}

func eventRows(t *testing.T, f *testserver.SightFixture, path string, reader eventReader) (ids []int64, rows map[int64]string) {
	t.Helper()
	response := readEventList(t, f, path, reader, nil)
	apitest.RequireTaken(t, path+" as "+reader.name, response, http.StatusOK)
	rows = map[int64]string{}
	for _, row := range eventItems(t, path, response) {
		var event struct {
			ID int64 `json:"id"`
		}
		if err := json.Unmarshal(row, &event); err != nil {
			t.Fatal(err)
		}
		ids, rows[event.ID] = append(ids, event.ID), string(row)
	}
	return ids, rows
}

// TestTheEventLogLeavesOutTheEventsOfAHiddenProject plants one event for each way in which an event can belong to a project or to
// an agent of it. A full member who once wrote in the project and is no longer on its list gets none of the hidden ones and each of
// the visible ones, and the pages of the list count only what that member gets. The same holds for an agent of a
// member who is on the list, whose token names only another project. Controls: that member gets every event, so does an agent of
// theirs on the project itself, and so do the two others once the project is public.
func TestTheEventLogLeavesOutTheEventsOfAHiddenProject(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	apitest.SeedExec(t, f.Rig.Database, "tie the hidden agent to its owner", `insert into session_owners (session_id, login) values ($1, $2)`, f.HiddenSession, apitest.SightControl)
	after := apitest.EventHead(t, f.Rig.Database)
	testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, apitest.SightOutsider, "full", f.Hidden.Key)
	wrote := apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPost, "/api/v1/issues/"+f.Hidden.Issue+"/comments", map[string]any{"body": "Words of a former member"}, apitest.SightOutsider)
	apitest.RequireTaken(t, "write in the project while on its list", wrote, http.StatusCreated)
	apitest.AccessWrite(t, f.Rig.Database, "take the outsider off the project's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, f.Rig.Deps.Events, f.Hidden.Key, access.PrincipalPerson, apitest.SightOutsider, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	child, second := contracts.DispatchChildKeyField, contracts.DispatchSecondIssueField("result.recorded")
	hidden := []plantedEvent{
		{name: "an event that the outsider wrote", issue: f.Hidden.Issue, kind: "comment.created", actor: map[string]any{"kind": "user", "id": apitest.SightOutsider}},
		{name: "an event on the project", project: f.Hidden.Key, kind: "project.updated"},
		{name: "an event of an issue", issue: f.Hidden.Issue, kind: "comment.created"},
		{name: "an event of a document", document: f.Hidden.Document, kind: "artifact.renamed"},
		{name: "an event of an agent's own file", document: f.HiddenFile, kind: "artifact.renamed"},
		{name: "a hidden child of a visible issue", issue: f.Seen.Issue, kind: contracts.DispatchChildEventTypes()[0], payload: map[string]any{child: f.HiddenChild}},
		{name: "a visible child of a hidden issue", issue: f.Hidden.Issue, kind: contracts.DispatchChildEventTypes()[0], payload: map[string]any{child: f.Seen.Issue}},
		{name: "a result that a hidden issue recorded", issue: f.Seen.Issue, kind: "result.recorded", payload: map[string]any{second: f.Hidden.Issue}},
		{name: "a hidden issue's result taken back", issue: f.Seen.Issue, kind: "result.retracted", payload: map[string]any{second: f.Hidden.Issue}},
		{name: "a result that stands in for an earlier one", issue: f.Seen.Issue, kind: "result.superseded", payload: map[string]any{"result_id": "5d0c6f0e-8a7e-4c0e-9d0b-6a1f1b1c2d3e", "supersedes": "0f0b8e5a-2f54-4f0e-8a55-0c9b7d6e5f4a"}},
		{name: "a person's mark on a hidden agent", kind: "user_agent_state.updated", payload: map[string]any{"session_id": f.HiddenSession, "login": apitest.SightOutsider}},
		{name: "a conversation with a hidden agent", kind: "message.created", payload: map[string]any{"target": "session:" + f.HiddenSession}},
		{name: "an event that reached no holder of a role", issue: f.Seen.Issue, kind: model.RoleUndeliveredEventType, payload: map[string]any{contracts.UndeliveredProjectsField: []string{f.Hidden.Key}}},
		{name: "an event that nothing places", kind: "access_group.changed"},
	}
	visible := []plantedEvent{
		{name: "an event on the visible project", project: f.Seen.Key, kind: "project.updated"},
		{name: "an event of a visible issue", issue: f.Seen.Issue, kind: "comment.created"},
		{name: "an event of a visible document", document: f.Seen.Document, kind: "artifact.renamed"},
		{name: "a visible child", issue: f.Seen.Issue, kind: contracts.DispatchChildEventTypes()[0], payload: map[string]any{child: f.SeenWaiting}},
		{name: "a result of the visible issue", issue: f.Seen.Issue, kind: "result.recorded", payload: map[string]any{second: f.Seen.Issue}},
		{name: "a priority of the deployment", kind: "priority.updated"},
	}
	planted := slices.Concat(hidden, visible)
	for index := range planted {
		if planted[index].payload == nil {
			planted[index].payload = map[string]any{}
		}
	}
	plantEvents(t, f, planted)
	hidden, visible = planted[:len(hidden)], planted[len(hidden):]
	last := planted[len(planted)-1].id
	list := fmt.Sprintf("/api/v2/events?after=%d&before=%d", after, last+1)
	requireIn := func(path string, reader eventReader, sees bool) {
		t.Helper()
		_, rows := eventRows(t, f, path, reader)
		if words := strings.Contains(strings.Join(slices.Collect(maps.Values(rows)), "\n"), "Words of a former member"); words != sees {
			t.Errorf("%s as %s holds what the outsider wrote in the project: %t, want %t", path, reader.name, words, sees)
		}
		for _, event := range hidden {
			if _, held := rows[event.id]; held != sees {
				t.Errorf("%s as %s holds %s (%s): %t, want %t", path, reader.name, event.name, event.kind, held, sees)
			}
		}
		for _, event := range visible {
			if _, held := rows[event.id]; !held {
				t.Errorf("%s as %s does not hold %s (%s)", path, reader.name, event.name, event.kind)
			}
		}
	}
	require := func(reader eventReader, sees bool) {
		t.Helper()
		requireIn(fmt.Sprintf("/api/v1/events/log?after=%d", after), reader, sees)
		requireIn(list, reader, sees)
	}
	outsider, elsewhere := personReader(t, apitest.SightOutsider), agentReader(t, f, apitest.SightControl, f.Seen.Key)
	require(outsider, false)
	require(elsewhere, false)
	require(personReader(t, apitest.SightControl), true)
	require(agentReader(t, f, apitest.SightControl, f.Hidden.Key), true)

	whole, _ := eventRows(t, f, list, outsider)
	var paged []int64
	for offset := range len(whole) + 1 {
		page, _ := eventRows(t, f, fmt.Sprintf("%s&limit=1&offset=%d", list, offset), outsider)
		paged = append(paged, page...)
	}
	if !slices.Equal(paged, whole) {
		t.Errorf("one event a page gives the outsider %v, want the events of the whole list %v", paged, whole)
	}

	f.HiddenNoLonger(t)
	testserver.SettleServed(t, f.Rig.Served)
	require(outsider, true)
	require(elsewhere, true)
}

// TestTheEventPagesAnswerAHiddenIssueAsAMissingOne asks for the events of a hidden issue, of one that nobody holds and of a visible
// one. An outsider's pages of the first two are alike, and so are those of an agent whose token names only another project, though its
// person is on the list. Controls: that member and an agent of theirs on the project get the hidden issue's events, and so does the
// outsider once the project is public.
func TestTheEventPagesAnswerAHiddenIssueAsAMissingOne(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	missing := f.Hidden.Key + "-404"
	path := "/api/v2/events/pages?" + url.Values{"issue": {f.Hidden.Issue, missing, f.Seen.Issue}}.Encode()
	type page struct {
		Issue  string            `json:"issue_key"`
		Events []json.RawMessage `json:"events"`
		Error  *struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		} `json:"error"`
	}
	read := func(reader eventReader) (hidden, absent, seen page) {
		t.Helper()
		response := readEventList(t, f, path, reader, nil)
		apitest.RequireTaken(t, path+" as "+reader.name, response, http.StatusOK)
		pages := apitest.DecodeBody[struct {
			Pages []page `json:"pages"`
		}](t, response).Pages
		if len(pages) != 3 {
			t.Fatalf("%s gets %d pages, want 3: %s", reader.name, len(pages), response.Body)
		}
		return pages[0], pages[1], pages[2]
	}
	requireSeen := func(reader eventReader) {
		t.Helper()
		if hidden, _, _ := read(reader); hidden.Error != nil || len(hidden.Events) == 0 {
			t.Errorf("%s gets %+v for the hidden issue, want its events", reader.name, hidden)
		}
	}
	for _, reader := range []eventReader{personReader(t, apitest.SightOutsider), agentReader(t, f, apitest.SightControl, f.Seen.Key)} {
		hidden, absent, seen := read(reader)
		if hidden.Error == nil || absent.Error == nil || hidden.Error.Code != absent.Error.Code || len(hidden.Events) != 0 ||
			strings.ReplaceAll(hidden.Error.Error, f.Hidden.Issue, missing) != absent.Error.Error {
			t.Errorf("%s gets %+v for a hidden issue and %+v for a missing one, want them alike", reader.name, hidden, absent)
		}
		if seen.Error != nil || len(seen.Events) == 0 {
			t.Errorf("%s gets %+v for the visible issue, want its events", reader.name, seen)
		}
	}
	requireSeen(personReader(t, apitest.SightControl))
	requireSeen(agentReader(t, f, apitest.SightControl, f.Hidden.Key))
	f.HiddenNoLonger(t)
	requireSeen(personReader(t, apitest.SightOutsider))
}

// TestEventListsNameNothingOfAHiddenProject plants events of a visible issue and a visible document, each of which names one hidden
// thing. An outsider gets each event without that name in every list, and so does an agent whose token names only another project,
// though its person is on the list. A limited member does in the lists of the issue and the document, which are open to them.
// Controls: the member on the list and an agent of theirs on the project get the name, and so do the first two once the project is
// public.
func TestEventListsNameNothingOfAHiddenProject(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	const title = "The title of a hidden agent's session"
	agent := map[string]any{"kind": "session", "id": f.HiddenSession, "origin": map[string]any{"session_title": title}}
	planted := []plantedEvent{
		{name: "an actor whose event names no project", issue: f.Seen.Issue, kind: "comment.edited", actor: agent},
		{name: "an actor of the hidden project", issue: f.Seen.Issue, kind: "issue.updated", actor: map[string]any{"kind": "session", "id": f.HiddenSession, "project": f.Hidden.Key}},
		{name: "the agent that acted for a person", issue: f.Seen.Issue, kind: "comment.resolved", actor: map[string]any{"kind": "user", "id": "alice", "act": map[string]any{"session": f.HiddenSession}}},
		{name: "an author in the payload", issue: f.Seen.Issue, kind: "suggestion.created", payload: map[string]any{"author": agent}},
		{name: "a follower of a question", issue: f.Seen.Issue, kind: "comment.answered", payload: map[string]any{"ask_sessions": []string{f.HiddenSession}}},
		{name: "a follower of an approval", issue: f.Seen.Issue, kind: "artifact.approved", payload: map[string]any{"approval_followers": map[string]any{f.HiddenSession: 1}}},
		{name: "the agent that a delivery reached", issue: f.Seen.Issue, kind: "comment.delivery", payload: map[string]any{"session_id": f.HiddenSession}},
		{name: "the session that worked a step", issue: f.Seen.Issue, kind: model.StepRecordedEventType, payload: map[string]any{"issue": f.Seen.Issue, "session": f.HiddenSession}},
		{name: "an issue that a text names", issue: f.Seen.Issue, kind: "references.published", payload: map[string]any{"references_changed": []map[string]any{{"kind": "issue", "id": f.Hidden.Issue}}}},
		{name: "a result of a hidden issue", issue: f.Seen.Issue, kind: model.CheckStateChangedEventType, payload: map[string]any{"issue": f.Seen.Issue, "state": "yes", "results": []string{f.Hidden.Result}, "roles": []string{"tester"}}},
		{name: "an actor of a document's event", document: f.Seen.Document, kind: "artifact.renamed", actor: agent},
	}
	for index := range planted {
		if planted[index].payload == nil {
			planted[index].payload = map[string]any{}
		}
	}
	after := apitest.EventHead(t, f.Rig.Database)
	plantEvents(t, f, planted)
	named := func(row string) []string {
		return slices.DeleteFunc([]string{f.HiddenSession, title, `"` + f.Hidden.Key + `"`, f.Hidden.Issue, f.Hidden.Result}, func(name string) bool { return !strings.Contains(row, name) })
	}
	lists := map[string]func(plantedEvent) bool{
		fmt.Sprintf("/api/v2/events?after=%d", after):                func(plantedEvent) bool { return true },
		fmt.Sprintf("/api/v1/events/log?after=%d", after):            func(plantedEvent) bool { return true },
		"/api/v1/issues/" + f.Seen.Issue + "/events?after=999":       func(event plantedEvent) bool { return event.issue != "" },
		"/api/v1/artifacts/" + f.Seen.Document + "/events?after=999": func(event plantedEvent) bool { return event.document != "" },
		"/api/v2/issues/" + f.Seen.Issue + "/events?after=999":       func(event plantedEvent) bool { return event.issue != "" },
		"/api/v2/artifacts/" + f.Seen.Document + "/events?after=999": func(event plantedEvent) bool { return event.document != "" },
	}
	apitest.SeedExec(t, f.Rig.Database, "count the planted events", `update issues set last_seq = 2000 where key = $1`, f.Seen.Issue)
	apitest.SeedExec(t, f.Rig.Database, "count the planted event of the document", `update artifacts set last_seq = 2000 where id = $1`, f.Seen.Document)
	require := func(reader eventReader, sees bool) {
		t.Helper()
		for path, lists := range lists {
			if reader.name == apitest.SightRestricted && !strings.Contains(path, "/events?after=999") {
				continue
			}
			_, rows := eventRows(t, f, path, reader)
			for _, event := range planted {
				row, held := rows[event.id]
				if held != lists(event) {
					t.Errorf("%s as %s lists %s: %t, want %t", path, reader.name, event.name, held, lists(event))
				}
				if names := named(row); held && (len(names) != 0) != sees {
					t.Errorf("%s as %s: %s names %v of the hidden project, want a name: %t: %s", path, reader.name, event.name, names, sees, row)
				}
			}
		}
		if reader.name == apitest.SightRestricted {
			return
		}
		path := "/api/v2/events/pages?issue=" + f.Seen.Issue
		response := readEventList(t, f, path, reader, nil)
		apitest.RequireTaken(t, path+" as "+reader.name, response, http.StatusOK)
		if names := named(response.Body.String()); (len(names) != 0) != sees {
			t.Errorf("%s as %s names %v of the hidden project, want a name: %t", path, reader.name, names, sees)
		}
	}
	outsider, elsewhere := personReader(t, apitest.SightOutsider), agentReader(t, f, apitest.SightControl, f.Seen.Key)
	require(outsider, false)
	require(personReader(t, apitest.SightRestricted), false)
	require(elsewhere, false)
	require(personReader(t, apitest.SightControl), true)
	require(agentReader(t, f, apitest.SightControl, f.Hidden.Key), true)
	f.HiddenNoLonger(t)
	require(outsider, true)
	require(elsewhere, true)
}

// TestAnEventKeepsTheVisibleOneOfTwoDocumentsThatItCites plants, on a visible issue and on a visible document, an event that cites a
// hidden and a visible document: once with the project that Dispatch stores beside each, and once in the older form without it. An
// outsider, a limited member and an agent on another project get the visible one alone from the lists of that issue and that document.
// Control: a member on the hidden project's list gets both, and so does an agent of theirs on it.
func TestAnEventKeepsTheVisibleOneOfTwoDocumentsThatItCites(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	cites := func(noted bool) map[string]any {
		var entries []map[string]any
		for _, project := range []apitest.ProjectFixture{f.Hidden, f.Seen} {
			entry := map[string]any{"kind": "artifact", "id": project.Document, "ref": "dispatch://" + project.Key + "/artifact/cited-notes"}
			if noted {
				entry["project"] = project.Key
			}
			entries = append(entries, entry)
		}
		return map[string]any{"references_changed": entries}
	}
	planted := []plantedEvent{
		{name: "an issue's event that notes each project", issue: f.Seen.Issue, kind: "references.published", payload: cites(true)},
		{name: "an issue's event of the older form", issue: f.Seen.Issue, kind: "references.published", payload: cites(false)},
		{name: "a document's event that notes each project", document: f.Seen.Document, kind: "artifact.version", payload: cites(true)},
		{name: "a document's event of the older form", document: f.Seen.Document, kind: "artifact.version", payload: cites(false)},
	}
	plantEvents(t, f, planted)
	apitest.SeedExec(t, f.Rig.Database, "count the planted events", `update issues set last_seq = 2000 where key = $1`, f.Seen.Issue)
	apitest.SeedExec(t, f.Rig.Database, "count the planted events of the document", `update artifacts set last_seq = 2000 where id = $1`, f.Seen.Document)
	unseen := []eventReader{personReader(t, apitest.SightOutsider), personReader(t, apitest.SightRestricted), agentReader(t, f, apitest.SightControl, f.Seen.Key)}
	seen := []eventReader{personReader(t, apitest.SightControl), agentReader(t, f, apitest.SightControl, f.Hidden.Key)}
	for _, base := range []string{"/api/v1", "/api/v2"} {
		for index, reader := range slices.Concat(unseen, seen) {
			sees := index >= len(unseen)
			for _, event := range planted {
				path := base + "/issues/" + event.issue + "/events?after=999"
				if event.document != "" {
					path = base + "/artifacts/" + event.document + "/events?after=999"
				}
				_, rows := eventRows(t, f, path, reader)
				row, held := rows[event.id]
				if !held {
					t.Errorf("%s as %s does not hold %s", path, reader.name, event.name)
					continue
				}
				var cited struct {
					Payload struct {
						Changed []struct {
							ID string `json:"id"`
						} `json:"references_changed"`
					} `json:"payload"`
				}
				if err := json.Unmarshal([]byte(row), &cited); err != nil {
					t.Fatal(err)
				}
				var ids []string
				for _, entry := range cited.Payload.Changed {
					ids = append(ids, entry.ID)
				}
				want := []string{f.Seen.Document}
				if sees {
					want = []string{f.Hidden.Document, f.Seen.Document}
				}
				if !slices.Equal(ids, want) || strings.Contains(row, `"`+f.Hidden.Key+`"`) || strings.Contains(row, "//"+f.Hidden.Key+"/") != sees {
					t.Errorf("%s as %s: %s cites %v, want %v: %s", path, reader.name, event.name, ids, want, row)
				}
			}
		}
	}
}

// TestAnIssuesEventListFollowsWhichAgentsItsReaderSees moves an agent to the hidden project, which writes no event on the issue that
// the agent wrote on. A reader who asks again with the ETag of the answer that named the agent gets a new answer without the name.
// Control: with nothing moved, the ETag answers 304.
func TestAnIssuesEventListFollowsWhichAgentsItsReaderSees(t *testing.T) {
	t.Parallel()
	const agent = "session-that-moves-0001"
	f := testserver.NewSightFixture(t)
	plantEvents(t, f, []plantedEvent{{
		name: "the agent's event", issue: f.Seen.Issue, kind: "comment.edited", actor: map[string]any{"kind": "session", "id": agent}, payload: map[string]any{},
	}})
	place := func(project string) {
		t.Helper()
		apitest.SeedExec(t, f.Rig.Database, "place the agent in "+project, `insert into session_projects (session_id, project_key) values ($1, $2)`, agent, project)
	}
	place(f.Seen.Key)
	read := func(path, etag string, status int, names bool) string {
		t.Helper()
		header := http.Header{}
		if etag != "" {
			header.Set("If-None-Match", etag)
		}
		response := readEventList(t, f, path, personReader(t, apitest.SightOutsider), header)
		apitest.RequireTaken(t, path, response, status)
		if strings.Contains(response.Body.String(), agent) != names {
			t.Errorf("the answer %d names the agent: %t, want %t: %s", status, !names, names, response.Body)
		}
		return response.Header().Get("ETag")
	}
	paths := []string{"/api/v1/issues/" + f.Seen.Issue + "/events", "/api/v2/issues/" + f.Seen.Issue + "/events"}
	named := map[string]string{}
	for _, path := range paths {
		named[path] = read(path, "", http.StatusOK, true)
		read(path, named[path], http.StatusNotModified, false)
	}
	place(f.Hidden.Key)
	for _, path := range paths {
		unnamed := read(path, named[path], http.StatusOK, false)
		read(path, unnamed, http.StatusNotModified, false)
	}
}

// TestTheLogTellsOfAVisibleChildByItsOwnEvents changes the status of a visible issue under a hidden parent, takes it out from under
// the parent and puts it back. An outsider and an agent on another project get none of the parent's events of these changes, and for
// each of them an event of the issue itself, which does not name the parent. Control: a member on the hidden project's list gets the
// parent's three events too, and so does an agent of theirs on it.
func TestTheLogTellsOfAVisibleChildByItsOwnEvents(t *testing.T) {
	t.Parallel()
	f := testserver.NewSightFixture(t)
	unseen := []eventReader{personReader(t, apitest.SightOutsider), agentReader(t, f, apitest.SightControl, f.Seen.Key)}
	seen := []eventReader{personReader(t, apitest.SightControl), agentReader(t, f, apitest.SightControl, f.Hidden.Key)}
	child := apitest.CreatedIssue(t, "file a visible child of the hidden issue", f.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": f.Seen.Key, "title": "A visible child", "parent": f.Hidden.Issue, "force": true})).Key
	for kind, change := range map[string]map[string]any{
		contracts.DispatchChildStatus: {"status": "in_progress"}, contracts.DispatchChildRemoved: {"parent": nil}, contracts.DispatchChildAdded: {"parent": f.Hidden.Issue},
	} {
		if kind == contracts.DispatchChildAdded {
			apitest.RequireTaken(t, "take the child out first", f.Rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"parent": nil}), http.StatusOK)
		} else {
			apitest.RequireTaken(t, "put the child under the hidden issue first", f.Rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"parent": f.Hidden.Issue}), http.StatusOK)
		}
		after := apitest.EventHead(t, f.Rig.Database)
		apitest.RequireTaken(t, "change the child for "+kind, f.Rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child, change), http.StatusOK)
		testserver.SettleServed(t, f.Rig.Served)
		for _, base := range []string{"/api/v1/events/log", "/api/v2/events"} {
			path := fmt.Sprintf("%s?after=%d", base, after)
			for index, reader := range slices.Concat(unseen, seen) {
				sees := index >= len(unseen)
				_, rows := eventRows(t, f, path, reader)
				own, parents := 0, 0
				for _, row := range rows {
					var event struct {
						Issue string `json:"issue_key"`
						Type  string `json:"type"`
					}
					if err := json.Unmarshal([]byte(row), &event); err != nil {
						t.Fatal(err)
					}
					switch {
					case event.Type == kind:
						parents++
					case event.Issue == child && strings.HasPrefix(event.Type, "issue."):
						own++
					}
					if !sees && strings.Contains(row, f.Hidden.Issue) {
						t.Errorf("%s as %s names the hidden parent: %s", path, reader.name, row)
					}
				}
				if own == 0 || (parents != 0) != sees {
					t.Errorf("%s as %s holds %d events of the child itself and %d of %s, want some and %t: %v", path, reader.name, own, parents, kind, sees, rows)
				}
			}
		}
	}
}
