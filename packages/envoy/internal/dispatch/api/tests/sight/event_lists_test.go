//go:build testhooks

package sight_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type plantedEvent struct {
	name, project, issue, document string
	kind, maker                    string
	actor, payload                 map[string]any
	direct                         bool
	id                             int64
	seq                            int
	forNobody, closed              bool
}

func plantEvents(t *testing.T, f *routedrives.SightFixture, events []plantedEvent) {
	t.Helper()
	person := map[string]any{"kind": "user", "id": "alice"}
	for index := range events {
		event := &events[index]
		if event.actor == nil {
			event.actor = person
		}
		if event.project+event.issue+event.document != "" && event.seq == 0 {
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

func seedStepRun(t *testing.T, database *store.Store, id, issue string, maker model.Actor, generation int64) {
	t.Helper()
	apitest.AccessWrite(t, database, "the run "+id+" of "+issue, func(tx pgx.Tx) error {
		_, _, err := workflowstore.PutStep(t.Context(), tx, workflowstore.StepWrite{
			ID: id, Issue: issue, Task: new("default"), Kind: new(workflowstore.StepKindStep), Role: new("implementer"), Place: new(1), Generation: &generation,
		}, maker, apitest.StepStart)
		return err
	})
}

func plantDocumentQuestion(t *testing.T, f *routedrives.SightFixture, document string) string {
	t.Helper()
	id := uuid.NewString()
	apitest.SeedExec(t, f.Rig.Database, "ask a question on a document", `insert into asks (id, artifact_id, author, question)
		values ($1::uuid, $2::uuid, '{"kind":"user","id":"alice"}', 'Which one?')`, id, document)
	return id
}

func plantedAuthor(author, writer string) model.Actor {
	kind, id, _ := strings.Cut(author, ":")
	if kind == "person" {
		kind = "user"
	}
	actor := model.Actor{Kind: kind, ID: id}
	if writer != "" {
		actor.Act = &model.ActorAct{Session: writer}
	}
	return actor
}

func plantMessage(t *testing.T, f *routedrives.SightFixture, author, target string) string {
	t.Helper()
	return plantMessageBy(t, f, "", nil, author, target)
}

func plantMessageBy(t *testing.T, f *routedrives.SightFixture, writer string, answers *string, author, target string) string {
	t.Helper()
	id := uuid.NewString()
	apitest.SeedExec(t, f.Rig.Database, "keep a direct post as a message", `
		insert into messages (id, in_reply_to, target, author, body) values ($1, $2, $3, $4, 'A note')
	`, id, answers, target, plantedAuthor(author, writer))
	return id
}

func plantDirectComment(t *testing.T, f *routedrives.SightFixture, author, session string) string {
	t.Helper()
	return plantDirectCommentBy(t, f, "", nil, author, session)
}

func plantDirectCommentBy(t *testing.T, f *routedrives.SightFixture, writer string, answers *string, author, session string) string {
	t.Helper()
	id := uuid.NewString()
	apitest.SeedExec(t, f.Rig.Database, "keep a direct post as a comment", `
		insert into comments (id, direct_session_id, reply_to, answers, author, body)
		values ($1, $2, coalesce((select answered.reply_to from comments answered where answered.id = $3), $3), $4, $5, 'A note')
	`, id, session, answers, answers, plantedAuthor(author, writer))
	return id
}

type eventReader struct {
	name    string
	marks   string
	ownOnly bool
	request func(path string) *http.Request
}

func (reader eventReader) gets(event plantedEvent, sees bool) bool {
	return (!event.direct || !reader.ownOnly) && (!event.closed || sees)
}

func personReader(t *testing.T, login string) eventReader {
	return eventReader{name: login, marks: login, ownOnly: login == apitest.SightRestricted, request: func(path string) *http.Request {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		for name, values := range apitest.AsUser(login) {
			request.Header[name] = values
		}
		return request
	}}
}

func agentReader(t *testing.T, f *routedrives.SightFixture, project string) eventReader {
	t.Helper()
	return tokenReader(t, f, apitest.PersonScopedTokenAnswer, project)
}

func tokenReader(t *testing.T, f *routedrives.SightFixture, form func(jkt string) ciphertoken.Introspection, project string) eventReader {
	t.Helper()
	return tokenReaderOf(t, f, apitest.SightControl, form, project)
}

func sessionReader(t *testing.T, f *routedrives.SightFixture, session, project string) eventReader {
	t.Helper()
	return tokenReaderAs(t, f, session, apitest.SightOutsider, apitest.PersonScopedTokenAnswer, project)
}

func tokenReaderOf(t *testing.T, f *routedrives.SightFixture, person string, form func(jkt string) ciphertoken.Introspection, project string) eventReader {
	t.Helper()
	return tokenReaderAs(t, f, uuid.NewString(), person, form, project)
}

func tokenReaderAs(t *testing.T, f *routedrives.SightFixture, session, person string, form func(jkt string) ciphertoken.Introspection, project string) eventReader {
	t.Helper()
	caller := testserver.NewBrokerCaller(t)
	answer := form(caller.Jkt)
	name := "an agent of " + person + " with a token of the form " + answer.ProjectScope + " on " + project
	token := name + ", " + uuid.NewString()
	answer.Session, answer.Person, answer.Projects = session, person, []string{project}
	f.Rig.Broker.Says(token, answer)
	return eventReader{name: name, ownOnly: answer.ProjectScope == cipheroauth.ProjectScopeNamed, request: func(path string) *http.Request {
		return caller.Presenting(t, http.MethodGet, path, token, nil)
	}}
}

func sharedTokenReader(t *testing.T) eventReader {
	return eventReader{name: "a program with the shared token", request: func(path string) *http.Request {
		request := httptest.NewRequestWithContext(t.Context(), http.MethodGet, path, nil)
		request.Header.Set("Authorization", "Bearer agent-token")
		return request
	}}
}

func readEventList(t *testing.T, f *routedrives.SightFixture, path string, reader eventReader) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	f.Rig.Handler.ServeHTTP(response, reader.request(path))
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

func eventRows(t *testing.T, f *routedrives.SightFixture, path string, reader eventReader) (ids []int64, rows map[int64]string) {
	t.Helper()
	response := readEventList(t, f, path, reader)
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
// member who is on the list, whose token names only another project, whether the token was issued for that person or for one project,
// for an agent of the outsider whose token names the hidden project itself, and for a program with the shared token. A person's own
// mark on a hidden agent is the exception: that person gets it at their own sign-in, and no agent of theirs does.
// Controls: that member gets every event, so does an agent of theirs with either token on the project itself, and so do the others
// once the project is public.
func TestTheEventLogLeavesOutTheEventsOfAHiddenProject(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
	const seen = "session-in-seen-0001"
	apitest.SeedExec(t, f.Rig.Database, "tie the hidden agent to its owner", `insert into session_owners (session_id, login) values ($1, $2)`, f.HiddenSession, apitest.SightControl)
	apitest.SeedExec(t, f.Rig.Database, "place the visible agent", `insert into session_projects (session_id, project_key) values ($1, $2)`, seen, f.Seen.Key)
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
		{name: "a conversation with a hidden agent", kind: "message.created", payload: map[string]any{"id": plantMessage(t, f, "person:alice", "session:"+f.HiddenSession)}},
		{name: "an event that reached no holder of a role", issue: f.Seen.Issue, kind: model.RoleUndeliveredEventType, payload: map[string]any{contracts.UndeliveredProjectsField: []string{f.Hidden.Key}}},
		{name: "a conversation with a hidden agent that is kept as a comment", kind: "comment.created",
			payload: map[string]any{"id": plantDirectComment(t, f, "person:alice", f.HiddenSession)}},
		{name: "another person's mark on a hidden agent", kind: "user_agent_state.updated", payload: map[string]any{"session_id": f.HiddenSession, "login": "alice"}},
		{name: "the outsider's own mark on a hidden agent", kind: "user_agent_state.updated", maker: apitest.SightOutsider,
			payload: map[string]any{"session_id": f.HiddenSession, "login": apitest.SightOutsider}},
		{name: "an event that nothing places", kind: "access_group.changed"},
	}
	visible := []plantedEvent{
		{name: "an event on the visible project", project: f.Seen.Key, kind: "project.updated"},
		{name: "an event of a visible issue", issue: f.Seen.Issue, kind: "comment.created"},
		{name: "an event of a visible document", document: f.Seen.Document, kind: "artifact.renamed"},
		{name: "a visible child", issue: f.Seen.Issue, kind: contracts.DispatchChildEventTypes()[0], payload: map[string]any{child: f.SeenWaiting}},
		{name: "a result of the visible issue", issue: f.Seen.Issue, kind: "result.recorded", payload: map[string]any{second: f.Seen.Issue}},
		{name: "a priority of the deployment", kind: "priority.updated"},
		{name: "a person's mark on a visible agent", kind: "user_agent_state.updated", payload: map[string]any{"session_id": seen, "login": "alice"}},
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
			want := sees || event.maker != "" && event.maker == reader.marks
			if _, held := rows[event.id]; held != want {
				t.Errorf("%s as %s holds %s (%s): %t, want %t", path, reader.name, event.name, event.kind, held, want)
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
	outsider, elsewhere := personReader(t, apitest.SightOutsider), agentReader(t, f, f.Seen.Key)
	onProject := tokenReader(t, f, apitest.LiveNamedToken, f.Seen.Key)
	unseen := []eventReader{
		outsider, elsewhere, onProject, sharedTokenReader(t),
		tokenReaderOf(t, f, apitest.SightOutsider, apitest.PersonScopedTokenAnswer, f.Hidden.Key),
		tokenReaderOf(t, f, apitest.SightOutsider, apitest.LiveNamedToken, f.Hidden.Key),
	}
	for _, reader := range unseen {
		require(reader, false)
	}
	require(personReader(t, apitest.SightControl), true)
	require(agentReader(t, f, f.Hidden.Key), true)
	require(tokenReader(t, f, apitest.LiveNamedToken, f.Hidden.Key), true)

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
	for _, reader := range unseen {
		require(reader, true)
	}
}

// TestTheLogAtAPastTimeGoesByTodaysAccess reads the event log as of a time when more people saw a project than do now: one more member
// was on its list, or it was public. Today a full member who is not on the list gets none of its events, neither from the log as it is
// nor as of that time, also the one who saw them then. Each gets the events of a visible project, those alone that the time holds.
// Controls: before the change each of them who saw the project gets its events as of the same time, and a member on its list gets them
// after the change too.
func TestTheLogAtAPastTimeGoesByTodaysAccess(t *testing.T) {
	t.Parallel()
	const never = "never@example.com"
	for name, row := range map[string]struct {
		open, shut func(t *testing.T, f *routedrives.SightFixture)
		sawIt      []string
		neverSaw   []string
	}{
		"a member was on the list": {
			open: func(t *testing.T, f *routedrives.SightFixture) {
				testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, apitest.SightOutsider, "full", f.Hidden.Key)
			},
			shut: func(t *testing.T, f *routedrives.SightFixture) {
				apitest.AccessWrite(t, f.Rig.Database, "take the outsider off the project's list", func(tx pgx.Tx) error {
					_, _, err := access.RemovePrincipal(t.Context(), tx, f.Rig.Deps.Events, f.Hidden.Key, access.PrincipalPerson, apitest.SightOutsider,
						model.Actor{Kind: "user", ID: "alice"})
					return err
				})
			},
			sawIt: []string{apitest.SightOutsider}, neverSaw: []string{never},
		},
		"the project was public": {
			open: func(t *testing.T, f *routedrives.SightFixture) { f.HiddenNoLonger(t) },
			shut: func(t *testing.T, f *routedrives.SightFixture) {
				testserver.MakeProjectPrivate(t, f.Rig.Database, f.Rig.Deps, f.Hidden.Key)
			},
			sawIt: []string{apitest.SightOutsider, never},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := routedrives.NewSightFixture(t)
			testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, never, "full", "")
			row.open(t, f)
			log := fmt.Sprintf("/api/v1/events/log?after=%d", apitest.EventHead(t, f.Rig.Database))
			nothing := map[string]any{}
			then := []plantedEvent{
				{name: "an event of a visible issue", issue: f.Seen.Issue, kind: "comment.created", payload: nothing},
				{name: "an event on the project", project: f.Hidden.Key, kind: "project.updated", payload: nothing},
				{name: "an event of an issue", issue: f.Hidden.Issue, kind: "comment.created", payload: nothing},
				{name: "an event of a document", document: f.Hidden.Document, kind: "artifact.renamed", payload: nothing},
				{name: "an event of an agent's own file", document: f.HiddenFile, kind: "artifact.renamed", payload: nothing},
				{name: "a conversation with a hidden agent", kind: "message.created",
					payload: map[string]any{"id": plantMessage(t, f, "person:alice", "session:"+f.HiddenSession)}},
			}
			plantEvents(t, f, then)
			cut := apitest.DatabaseCut(t, f.Rig.Database)
			apitest.AwaitDatabasePast(t, f.Rig.Database, cut.Time())
			later := []plantedEvent{
				{name: "a later event of the issue", issue: f.Hidden.Issue, kind: "comment.edited", payload: nothing},
				{name: "a later event of the visible issue", issue: f.Seen.Issue, kind: "comment.edited", payload: nothing},
			}
			require := func(when, path, login string, held []plantedEvent, left []plantedEvent) {
				t.Helper()
				_, rows := eventRows(t, f, path, personReader(t, login))
				for want, events := range map[bool][]plantedEvent{true: held, false: left} {
					for _, event := range events {
						if _, got := rows[event.id]; got != want {
							t.Errorf("%s, %s as %s holds %s: %t, want %t", when, path, login, event.name, got, want)
						}
					}
				}
			}
			past := testserver.WithAsOf(t, log, cut)
			for _, login := range append(slices.Clone(row.sawIt), apitest.SightControl) {
				require("before the change", past, login, then, nil)
			}
			for _, login := range row.neverSaw {
				require("before the change", past, login, then[:1], then[1:])
			}

			row.shut(t, f)
			plantEvents(t, f, later)
			for _, login := range slices.Concat(row.sawIt, row.neverSaw) {
				require("after the change", past, login, then[:1], slices.Concat(then[1:], later))
				require("after the change", log, login, slices.Concat(then[:1], later[1:]), slices.Concat(then[1:], later[:1]))
			}
			require("after the change", past, apitest.SightControl, then, later)
			require("after the change", log, apitest.SightControl, slices.Concat(then, later), nil)
		})
	}
}

// TestTheEventPagesAnswerAHiddenIssueAsAMissingOne asks for the events of a hidden issue, of one that nobody holds and of a visible
// one. An outsider's pages of the first two are alike, and so are those of an agent whose token names only another project, though its
// person is on the list. Controls: that member and an agent of theirs on the project get the hidden issue's events, and so does the
// outsider once the project is public.
func TestTheEventPagesAnswerAHiddenIssueAsAMissingOne(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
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
		response := readEventList(t, f, path, reader)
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
	for _, reader := range []eventReader{personReader(t, apitest.SightOutsider), agentReader(t, f, f.Seen.Key)} {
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
	requireSeen(agentReader(t, f, f.Hidden.Key))
	f.HiddenNoLonger(t)
	requireSeen(personReader(t, apitest.SightOutsider))
}

type namingEvent struct {
	plantedEvent
	hidden, kept []string
	instead      string
}

func (event namingEvent) check(t *testing.T, where, row string, sees bool) {
	t.Helper()
	for _, text := range event.hidden {
		if strings.Contains(row, text) != sees {
			t.Errorf("%s: %s holds %q: %t, want %t: %s", where, event.name, text, !sees, sees, row)
		}
	}
	if text := event.instead; text != "" && strings.Contains(row, text) == sees {
		t.Errorf("%s: %s holds %q: %t, want %t: %s", where, event.name, text, sees, !sees, row)
	}
	for _, text := range event.kept {
		if !strings.Contains(row, text) {
			t.Errorf("%s: %s does not hold %q: %s", where, event.name, text, row)
		}
	}
}

const (
	namedRepository = "acme/named"
	hiddenMerge     = "the merge of a pull request that a hidden issue links too"
)

func plantPullRequests(t *testing.T, f *routedrives.SightFixture) (seen, hidden int) {
	t.Helper()
	seen, hidden = 901, 902
	plantPullRequest(t, f, seen, &f.Seen.Issue)
	plantPullRequest(t, f, hidden, &f.Seen.Issue)
	apitest.SeedExec(t, f.Rig.Database, "link the pull request to the hidden issue",
		`insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, f.Hidden.Issue, pullRequestAddress(hidden))
	return seen, hidden
}

func pullRequestAddress(number int) string {
	return fmt.Sprintf("https://github.com/%s/pull/%d", namedRepository, number)
}

func plantPullRequest(t *testing.T, f *routedrives.SightFixture, number int, issue *string) {
	t.Helper()
	at, repository := time.Now().UTC(), namedRepository
	branch, source, attribution := "a-branch", "", &delivery.AttributionInputs{HeadRepo: &repository}
	if issue != nil {
		branch, source, attribution.BranchKeys = "legion/"+*issue, "branch", []string{*issue}
	}
	if err := delivery.UpsertPullRequest(t.Context(), f.Rig.Database.Pool, delivery.DeliveryPullRequest{
		Repo: namedRepository, Number: number, Title: "Work", URL: pullRequestAddress(number), Author: "octocat", CreatedAt: &at, MergedAt: &at, IssueKey: issue,
		Attribution: attribution,
	}); err != nil {
		t.Fatal(err)
	}
	if err := delivery.UpsertPullRequestHead(t.Context(), f.Rig.Database.Pool, nil, delivery.PullRequestHead{
		Repo: namedRepository, Number: number, HeadSHA: pullRequestCommit(number), HeadRef: branch, BaseRef: "main", State: "merged",
		IssueKey: issue, AttributionSource: source, AttributionComplete: true, Title: "Work", URL: pullRequestAddress(number), EventAt: &at, CheckedAt: &at,
	}); err != nil {
		t.Fatal(err)
	}
	storetest.StoreWholeRead(t, f.Rig.Database.Pool, namedRepository, number)
}

func pullRequestEventsOf(t *testing.T, f *routedrives.SightFixture) []namingEvent {
	t.Helper()
	seen, hidden := plantPullRequests(t, f)
	merge := strings.Repeat("d", 40)
	merged := func(number int) map[string]any {
		return map[string]any{"repository": namedRepository, "number": number, "head": pullRequestCommit(number), "merge": merge, "state": "merged", "base": "main", "protected": true}
	}
	ready := func(number int) map[string]any {
		return map[string]any{"repository": namedRepository, "number": number, "head": pullRequestCommit(number)}
	}
	return []namingEvent{
		{plantedEvent{name: hiddenMerge, issue: f.Seen.Issue, kind: "pull_request.finalized", payload: merged(hidden)},
			[]string{namedRepository, pullRequestCommit(hidden), merge}, nil, `"payload":{}`},
		{plantedEvent{name: "the readiness of a pull request that a hidden issue links too", issue: f.Seen.Issue, kind: "workflow.task.github_readiness.changed", payload: ready(hidden)},
			[]string{namedRepository, pullRequestCommit(hidden)}, nil, `"payload":{}`},
		{plantedEvent{name: "the merge of a pull request of the visible issue alone", issue: f.Seen.Issue, kind: "pull_request.finalized", payload: merged(seen)},
			nil, []string{namedRepository, pullRequestCommit(seen), merge, `"protected":true`}, ""},
		{plantedEvent{name: "the readiness of a pull request of the visible issue alone", issue: f.Seen.Issue, kind: "workflow.task.github_readiness.changed", payload: ready(seen)},
			nil, []string{namedRepository, pullRequestCommit(seen)}, ""},
	}
}

func pullRequestCommit(number int) string { return fmt.Sprintf("%040x", number) }

func namingEventsOf(t *testing.T, f *routedrives.SightFixture) []namingEvent {
	t.Helper()
	const title, seen, failed = "The title of a hidden agent's session", "session-in-seen-0001", `"the delivery failed"`
	apitest.SeedExec(t, f.Rig.Database, "place the visible agent", `insert into session_projects (session_id, project_key) values ($1, $2)`, seen, f.Seen.Key)
	apitest.SeedExec(t, f.Rig.Database, "the visible agent is the limited member's own", `insert into agent_sessions (id, person) values ($1, $2)
		on conflict (id) do update set person = excluded.person`, seen, apitest.SightRestricted)
	for session, person := range map[string]string{seen: apitest.SightOutsider, f.HiddenSession: apitest.SightControl} {
		apitest.SeedExec(t, f.Rig.Database, "tie "+session+" to its owner", `insert into session_owners (session_id, login) values ($1, $2)`, session, person)
	}
	agent, placed := map[string]any{"kind": "session", "id": f.HiddenSession}, map[string]any{"kind": "session", "id": f.HiddenSession, "project": f.Hidden.Key}
	cited := map[string]any{"references_changed": []map[string]any{{"kind": "issue", "id": f.Hidden.Issue}}}
	refused := "session " + f.HiddenSession + " (" + title + ") does not advertise btw"
	envelope := uuid.NewString()
	delivery := func(target string, session any, failure string) map[string]any {
		return map[string]any{"target": target, "attempt": 1, "delivery": "btw", "session_id": session, "envelope_id": envelope, "state": "failed", "error": failure}
	}
	named := func(session string) map[string]any {
		return map[string]any{"role": "tester", "session": session, "recorded_at": "2026-12-01T00:00:00Z"}
	}
	seenRun, hiddenRun := uuid.NewString(), uuid.NewString()
	alice := model.Actor{Kind: "user", ID: "alice"}
	seedStepRun(t, f.Rig.Database, hiddenRun, f.Seen.Issue, model.Actor{Kind: "session", ID: "legion-daemon:" + f.Hidden.Key}, 1)
	seedStepRun(t, f.Rig.Database, uuid.NewString(), f.Seen.Issue, alice, 2)
	seedStepRun(t, f.Rig.Database, seenRun, f.Seen.Issue, alice, 3)
	const words = "The words of the message that is answered"
	hiddenMessage, readMessage := plantMessage(t, f, "person:alice", "session:"+f.HiddenSession), plantMessage(t, f, "person:alice", "session:"+seen)
	answer := func(name, kind, message string, hidden, kept []string, instead string) namingEvent {
		return namingEvent{plantedEvent{name: name, kind: kind, direct: true, payload: map[string]any{
			"id": plantMessageBy(t, f, "", &readMessage, "session:"+seen, "session:"+seen), "body": "An answer", "target": "person:alice", "thread_target": "session:" + seen,
			"in_reply_to": message, "reply_body": words, "reply_block": map[string]any{"node": "message/" + message, "block_id": "b1", "text": words, "removed": false},
		}}, hidden, append(kept, "An answer", message), instead}
	}
	commentAnswer := func(name, post string, hidden, kept []string, instead string) namingEvent {
		return namingEvent{plantedEvent{name: name, kind: "comment.created", direct: true, payload: map[string]any{
			"id": plantDirectCommentBy(t, f, "", &readMessage, "session:"+seen, seen), "direct_session_id": seen, "body": "An answer",
			"reply_to": readMessage, "answers": post, "reply_block": map[string]any{"node": "comment/" + post, "block_id": "b1", "text": words, "removed": false},
			"reply_block_projects": []string{},
		}}, hidden, append(kept, "An answer", post), instead}
	}
	question := plantDocumentQuestion(t, f, f.Hidden.Document)
	hiddenRole, seenRole := "legion-"+strings.ToLower(f.Hidden.Key)+"-controller", "legion-"+strings.ToLower(f.Seen.Key)+"-controller"
	rows := []namingEvent{
		{plantedEvent{name: "an issue that a text names", kind: "references.published", payload: cited}, []string{f.Hidden.Issue}, nil, ""},
		{plantedEvent{name: "an issue that a document names", document: f.Seen.Document, kind: "artifact.version", payload: cited}, []string{f.Hidden.Issue}, nil, ""},
		{plantedEvent{name: "a question on a hidden document", kind: "references.published",
			payload: map[string]any{"references_changed": []map[string]any{{"kind": "ask", "id": question, "artifact_id": f.Hidden.Document}}}},
			[]string{question, f.Hidden.Document}, nil, ""},
		{plantedEvent{name: "a result of a hidden issue", kind: model.CheckStateChangedEventType,
			payload: map[string]any{"issue": f.Seen.Issue, "state": "yes", "results": []string{f.Hidden.Result}, "roles": []string{"tester"}}}, []string{f.Hidden.Result}, nil, ""},
		{plantedEvent{name: "the followers of a question", kind: "comment.answered", payload: map[string]any{"ask_sessions": []string{f.HiddenSession, seen}}},
			[]string{f.HiddenSession}, []string{seen}, ""},
		{plantedEvent{name: "the followers of an approval", kind: "artifact.approved", payload: map[string]any{"approval_followers": map[string]any{f.HiddenSession: 1, seen: 2}}},
			[]string{f.HiddenSession}, []string{seen}, ""},
		{plantedEvent{name: "a new follower", kind: "ask.follower_added", payload: map[string]any{"ask_id": f.Seen.Ask, "session_id": f.HiddenSession}},
			[]string{f.HiddenSession}, []string{`"session_id":`}, ""},
		{plantedEvent{name: "the holders of the roles", kind: "issue.role_holders_changed",
			payload: map[string]any{"key": f.Seen.Issue, "holders": []any{named(f.HiddenSession), named(seen)}, "previous_holders": []any{named(f.HiddenSession)}}},
			[]string{f.HiddenSession}, []string{`"holders":[{`, seen}, `"previous_holders":[]`},
		{plantedEvent{name: "the session that worked a step", kind: model.StepRecordedEventType, payload: map[string]any{"id": seenRun, "issue": f.Seen.Issue, "session": f.HiddenSession}},
			[]string{f.HiddenSession}, []string{`"session":`}, ""},
		{plantedEvent{name: "a run of a step after a visible one and one that the hidden project recorded", kind: model.StepRecordedEventType,
			payload: map[string]any{"id": seenRun, "issue": f.Seen.Issue, "attempt": 3}}, []string{`"attempt":3`}, []string{seenRun}, `"attempt":2`},
		{plantedEvent{name: "a step that the hidden project recorded", kind: model.StepRecordedEventType, closed: true,
			payload: map[string]any{"id": hiddenRun, "issue": f.Seen.Issue}}, nil, []string{hiddenRun}, ""},
		{plantedEvent{name: "a message that a hidden agent refused", kind: "message.delivery",
			payload: map[string]any{"message_id": uuid.NewString(), "target": "session:" + f.HiddenSession, "session_id": f.HiddenSession, "envelope_id": envelope, "title": title,
				"state": "failed", "error": refused}},
			[]string{title, "does not advertise"}, []string{`"session_id":"` + f.HiddenSession + `"`, `"envelope_id":"` + envelope + `"`, `"title":`}, failed},
		{plantedEvent{name: "a message to a role of no project that a hidden agent held", kind: "message.delivery", forNobody: true,
			payload: map[string]any{"message_id": uuid.NewString(), "target": "role:ops", "session_id": "", "envelope_id": nil, "title": title, "state": "failed", "error": "not delivered in time"}},
			[]string{title}, []string{"role:ops", "not delivered in time"}, `"title":""`},
		{plantedEvent{name: "a message to a role of the visible project that a hidden agent held", kind: "message.delivery", forNobody: true,
			payload: map[string]any{"message_id": uuid.NewString(), "target": "role:" + seenRole, "session_id": "", "envelope_id": nil, "title": title, "state": "failed", "error": "not delivered in time"}},
			[]string{title}, []string{"role:" + seenRole, "not delivered in time"}, `"title":""`},
		{plantedEvent{name: "a message that a visible agent refused", kind: "message.delivery",
			payload: map[string]any{"message_id": uuid.NewString(), "target": "session:" + seen, "session_id": seen, "title": "A visible title", "state": "failed", "error": "a visible reason"}},
			nil, []string{seen, "A visible title", "a visible reason"}, ""},
		{plantedEvent{name: "a direct message that a hidden agent failed in a visible one's place", kind: "message.delivery", direct: true, actor: agent,
			payload: map[string]any{"message_id": plantMessage(t, f, "person:alice", "session:"+seen), "target": "session:" + seen, "session_id": seen, "state": "failed", "error": "the hidden agent's reason"}},
			[]string{"the hidden agent's reason"}, []string{seen}, failed},
		{plantedEvent{name: "a direct message that a hidden agent tried again in another mode", kind: "message.delivery", direct: true, actor: agent,
			payload: map[string]any{"message_id": plantMessage(t, f, "person:alice", "session:"+seen), "target": "session:" + seen, "session_id": seen, "state": "failed", "error": core.PossiblySentReplacedText}},
			nil, []string{seen, core.PossiblySentReplacedText}, ""},
		{plantedEvent{name: "a direct post that a hidden agent failed in a visible one's place", kind: "comment.delivery", direct: true, actor: agent,
			payload: map[string]any{"comment_id": plantDirectComment(t, f, "person:alice", seen), "direct_session_id": seen, "target": "session:" + seen, "session_id": seen,
				"state": "failed", "error": "the hidden agent's reason"}},
			[]string{"the hidden agent's reason"}, []string{seen}, failed},
		{plantedEvent{name: "a direct post that a hidden agent tried again", kind: "comment.delivery", direct: true, actor: agent,
			payload: map[string]any{"comment_id": plantDirectComment(t, f, "person:alice", seen), "direct_session_id": seen, "target": "session:" + seen, "session_id": seen,
				"state": "failed", "error": core.SupersededText("post", false)}},
			nil, []string{seen, core.SupersededText("post", false)}, ""},
		{plantedEvent{name: "a mention that a hidden agent refused", kind: "comment.delivery", payload: delivery("session:"+f.HiddenSession, f.HiddenSession, refused)},
			[]string{title}, []string{`"session_id":"` + f.HiddenSession + `"`, `"envelope_id":"` + envelope + `"`}, failed},
		{plantedEvent{name: "a mention whose target alone names the hidden agent", kind: "comment.delivery", payload: delivery("session:"+f.HiddenSession, nil, "no live session")},
			[]string{"no live session"}, []string{f.HiddenSession}, failed},
		{plantedEvent{name: "a mention of a role of the hidden project", kind: "comment.created",
			payload: map[string]any{"body": "A note", "deliveries": []any{map[string]any{"comment_id": uuid.NewString(), "target": "role:" + hiddenRole, "attempt": 1, "session_id": f.HiddenSession,
				"envelope_id": envelope, "title": title, "state": "sent", "error": nil}},
				"mentions": []any{map[string]any{"target": "role:" + hiddenRole, "delivery": "btw", "session_id": seen}}}},
			[]string{f.HiddenSession, envelope, title, `"state":"sent"`, seen}, []string{"A note", "role:" + hiddenRole}, `"state":"queued"`},
		{plantedEvent{name: "a message to a role of the hidden project", kind: "message.created",
			payload: map[string]any{"target": "role:" + hiddenRole, "body": "A note", "deliveries": []any{map[string]any{"attempt": 1, "session_id": f.HiddenSession,
				"envelope_id": envelope, "title": title, "state": "sent", "error": nil}}}},
			[]string{f.HiddenSession, envelope, title, `"state":"sent"`}, []string{"A note", "role:" + hiddenRole}, `"state":"queued"`},
		{plantedEvent{name: "a post to a role of the visible project that a hidden agent got", kind: "comment.created", actor: map[string]any{"kind": "user", "id": apitest.SightRestricted},
			payload: map[string]any{"body": "A note", "deliveries": []any{map[string]any{"comment_id": uuid.NewString(), "target": "role:" + seenRole, "attempt": 1, "session_id": f.HiddenSession,
				"envelope_id": envelope, "title": title, "state": "sent", "error": nil}}}},
			[]string{title}, []string{"A note", "role:" + seenRole, `"state":"sent"`, `"session_id":"` + f.HiddenSession + `"`}, ""},
		{plantedEvent{name: "a mention of a role of the visible project", kind: "comment.delivery", payload: delivery("role:"+seenRole, nil, "no live session holds "+seenRole)},
			nil, []string{"no live session holds " + seenRole}, ""},
		{plantedEvent{name: "a message with its deliveries", kind: "message.created",
			payload: map[string]any{"target": "session:" + f.HiddenSession, "body": "A note", "deliveries": []any{map[string]any{"session_id": f.HiddenSession, "state": "failed", "error": refused}}}},
			[]string{title}, []string{"A note", `"session_id":"` + f.HiddenSession + `"`}, failed},
		answer("an answer to a message to a hidden agent", "message.answered", hiddenMessage, []string{words}, nil, `"reply_block":null`),
		answer("an answer to a message to a hidden agent, edited", "message.edited", hiddenMessage, []string{words}, nil, `"reply_block":null`),
		answer("an answer to a hidden agent, which wrote to a visible one for a person", "message.answered",
			plantMessageBy(t, f, f.HiddenSession, nil, "person:alice", "session:"+seen), []string{words}, nil, `"reply_block":null`),
		answer("an answer to a hidden agent, which wrote to a visible one in its own name", "message.answered",
			plantMessage(t, f, "session:"+f.HiddenSession, "session:"+seen), []string{words}, nil, `"reply_block":null`),
		answer("an answer to a message to a visible agent", "message.answered", readMessage, nil, []string{words}, ""),
		commentAnswer("a comment that answers a post to a hidden agent", hiddenMessage, []string{words}, nil, `"reply_block":null`),
		commentAnswer("a comment that answers a post to a visible agent", readMessage, nil, []string{words}, ""),
		{plantedEvent{name: "an actor whose event names no project", kind: "comment.edited", actor: agent}, nil, []string{f.HiddenSession}, ""},
		{plantedEvent{name: "an actor of the hidden project", kind: "issue.updated", actor: placed}, nil, []string{f.HiddenSession}, ""},
		{plantedEvent{name: "the agent that acted for a person", kind: "comment.resolved", actor: map[string]any{"kind": "user", "id": "alice", "act": map[string]any{"session": f.HiddenSession}}},
			nil, []string{f.HiddenSession}, ""},
		{plantedEvent{name: "an author in the payload", kind: "comment.created", payload: map[string]any{"author": placed}}, nil, []string{f.HiddenSession}, ""},
		{plantedEvent{name: "an actor of a document's event", document: f.Seen.Document, kind: "artifact.renamed", actor: agent}, nil, []string{f.HiddenSession}, ""},
	}
	rows = append(rows, pullRequestEventsOf(t, f)...)
	for index := range rows {
		row := &rows[index]
		if row.document == "" && !row.direct && !row.closed {
			row.issue = f.Seen.Issue
		}
		if row.payload == nil {
			row.payload = map[string]any{}
		}
	}
	return rows
}

func plantNamingRows(t *testing.T, f *routedrives.SightFixture, rows []namingEvent) {
	t.Helper()
	planted := make([]plantedEvent, len(rows))
	for index, row := range rows {
		planted[index] = row.plantedEvent
	}
	plantEvents(t, f, planted)
	for index := range rows {
		rows[index].plantedEvent = planted[index]
	}
}

func plantNamingEvents(t *testing.T, f *routedrives.SightFixture) (rows []namingEvent, after int64) {
	t.Helper()
	rows = namingEventsOf(t, f)
	after = apitest.EventHead(t, f.Rig.Database)
	plantNamingRows(t, f, rows)
	return rows, after
}

// TestEventListsNameNothingOfAHiddenProject plants events of a visible issue and a visible document, each of which holds something of
// a hidden project. An outsider gets each event without it in every list, and so does an agent whose token names only another project,
// though its person is on the list, whether the token was issued for that person or for one project. A limited member, whose own agent the
// visible one is, does in the lists of the issue and the document, which are open to them. What the event says of the visible project stays, and so do its
// authors, whatever project they are of. An answer in a conversation with a visible agent repeats the message that it answers to who
// may read that message alone; an agent whose token lacks its person's scope gets no such answer, since the visible agent acts for
// another person. A delivery to a role that names no session does not say whose title it holds, so while a project is private nobody
// gets that title. The event of a step that a writer of the hidden project recorded is in none of their lists, and a later run of that step
// gets the attempt that it has without that one, also in the log at a past time. Controls: the member on
// the list and an agent of theirs with either token on the project get each other event whole, and everyone gets each of them whole
// once the project is public.
func TestEventListsNameNothingOfAHiddenProject(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
	planted, after := plantNamingEvents(t, f)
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
	public := false
	require := func(reader eventReader, sees bool) {
		t.Helper()
		for path, lists := range lists {
			if reader.name == apitest.SightRestricted && !strings.Contains(path, "/events?after=999") {
				continue
			}
			_, got := eventRows(t, f, path, reader)
			for _, event := range planted {
				sees := public || sees && !event.forNobody
				row, held := got[event.id]
				if want := lists(event.plantedEvent) && reader.gets(event.plantedEvent, sees); held != want {
					t.Errorf("%s as %s lists %s: %t, want %t", path, reader.name, event.name, held, want)
				}
				if !held {
					continue
				}
				event.check(t, path+" as "+reader.name, row, sees)
			}
		}
	}
	unseen := []eventReader{personReader(t, apitest.SightOutsider), agentReader(t, f, f.Seen.Key), tokenReader(t, f, apitest.LiveNamedToken, f.Seen.Key)}
	for _, reader := range unseen {
		require(reader, false)
	}
	past := testserver.WithAsOf(t, fmt.Sprintf("/api/v1/events/log?after=%d", after), apitest.DatabaseCut(t, f.Rig.Database))
	_, then := eventRows(t, f, past, unseen[0])
	for _, event := range planted {
		if event.kind == model.StepRecordedEventType && !event.closed {
			event.check(t, past+" as "+unseen[0].name, then[event.id], false)
		}
	}
	require(personReader(t, apitest.SightRestricted), false)
	require(personReader(t, apitest.SightControl), true)
	require(agentReader(t, f, f.Hidden.Key), true)
	require(tokenReader(t, f, apitest.LiveNamedToken, f.Hidden.Key), true)
	f.HiddenNoLonger(t)
	public = true
	for _, reader := range unseen {
		require(reader, true)
	}
}

// TestAnIssuesEventsKeepWhatAHiddenIssueRecordedToThemselves plants, on a visible issue, what tells of a hidden one in an event that
// the issue's own list keeps: a result that the hidden issue recorded for the visible issue's check, its retraction and its successor,
// and a pull request whose attribution was decided by a text that names the hidden issue. An outsider, a limited member and an agent on
// another project get the check and the ids of the results and no other member, one that no rule names included, and the attribution without its reason. An event that reached no holder of a role
// shows nobody which projects were in it. Controls: a member on the hidden project's list gets each payload as it was written, an agent
// of theirs on it does too, and everyone gets the visible issue's own result whole.
func TestAnIssuesEventsKeepWhatAHiddenIssueRecordedToThemselves(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
	commit := strings.Repeat("c", 40)
	check := map[string]any{"check_issue": f.Seen.Issue, "check_artifact_id": f.Seen.Document, "check_block_id": "b-unit", "check_version": 3, "when": "before_merge"}
	pull := map[string]any{"repo": "acme/widgets", "number": 42, "url": "https://github.com/acme/widgets/pull/42", "from": nil, "to": f.Seen.Issue, "source": "branch"}
	with := func(base, more map[string]any) map[string]any {
		out := maps.Clone(base)
		maps.Copy(out, more)
		return out
	}
	text := func(value any) string {
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	attempt := map[string]any{"request_id": "step/one", "attempt_id": "step/one/" + f.Seen.Issue + "/b-unit/1", "ran": false, "a_later_member": "Words of its issue"}
	recorded := func(result, issue string) map[string]any {
		return with(with(check, attempt), map[string]any{"result_id": result, "issue": issue, "verdict": "fail", "role": "tester", "commit_sha": commit})
	}
	own := recorded(uuid.NewString(), f.Seen.Issue)
	undelivered := map[string]any{"event_id": 902, "event_type": "issue.updated", "role": "a-role", "reason": "copy_gone"}
	rows := []struct {
		plantedEvent
		shown map[string]any
	}{
		{plantedEvent{kind: "result.recorded", payload: recorded(f.Hidden.Result, f.Hidden.Issue)}, with(check, map[string]any{"result_id": f.Hidden.Result})},
		{plantedEvent{kind: "result.retracted", payload: with(check, map[string]any{"result_id": f.Hidden.Result, "issue": f.Hidden.Issue, "commit_sha": commit, "reason": "Words of the hidden issue"})}, with(check, map[string]any{"result_id": f.Hidden.Result})},
		{plantedEvent{kind: "result.superseded", payload: with(check, map[string]any{"result_id": f.Hidden.Result, "supersedes": f.Hidden.Result, "commit_sha": commit})},
			with(check, map[string]any{"result_id": f.Hidden.Result, "supersedes": f.Hidden.Result})},
		{plantedEvent{kind: "result.recorded", payload: own}, own},
		{plantedEvent{kind: "issue.pull_request_attribution_changed", payload: with(pull, map[string]any{"reason": f.Hidden.Issue + " mentioned in the title"})}, pull},
		{plantedEvent{kind: "issue.pull_request_attribution_changed", payload: with(pull, map[string]any{"reason": "the head branch legion/" + strings.ToLower(f.Hidden.Issue) + "-work"})}, pull},
		{plantedEvent{kind: "issue.pull_request_attribution_changed", payload: with(pull, map[string]any{"reason": "the head branch legion/" + strings.ToLower(f.Seen.Issue)})},
			with(pull, map[string]any{"reason": "the head branch legion/" + strings.ToLower(f.Seen.Issue)})},
		{plantedEvent{kind: model.RoleUndeliveredEventType, payload: with(undelivered, map[string]any{contracts.UndeliveredProjectsField: []string{f.Hidden.Key}})}, undelivered},
	}
	planted := make([]plantedEvent, len(rows))
	for index, row := range rows {
		planted[index] = row.plantedEvent
		planted[index].name, planted[index].issue = fmt.Sprintf("event %d (%s)", index, row.kind), f.Seen.Issue
	}
	plantEvents(t, f, planted)
	apitest.SeedExec(t, f.Rig.Database, "count the planted events", `update issues set last_seq = 2000 where key = $1`, f.Seen.Issue)
	require := func(reader eventReader, sees bool) {
		t.Helper()
		for _, base := range []string{"/api/v1", "/api/v2"} {
			path := base + "/issues/" + f.Seen.Issue + "/events?after=999"
			_, got := eventRows(t, f, path, reader)
			for index, event := range planted {
				want := rows[index].shown
				if sees && event.kind != model.RoleUndeliveredEventType {
					want = event.payload
				}
				var row struct {
					Payload map[string]any `json:"payload"`
				}
				if err := json.Unmarshal([]byte(got[event.id]), &row); err != nil {
					t.Errorf("%s as %s does not hold %s: %v", path, reader.name, event.name, err)
					continue
				}
				if text(row.Payload) != text(want) {
					t.Errorf("%s as %s gives %s as\n%s\nwant\n%s", path, reader.name, event.name, text(row.Payload), text(want))
				}
			}
		}
	}
	outsider := personReader(t, apitest.SightOutsider)
	require(outsider, false)
	require(personReader(t, apitest.SightRestricted), false)
	require(agentReader(t, f, f.Seen.Key), false)
	require(personReader(t, apitest.SightControl), true)
	require(agentReader(t, f, f.Hidden.Key), true)
	f.HiddenNoLonger(t)
	require(outsider, true)
}

// TestTheLogShowsADirectConversationToWhoMayReadItsMessage plants direct posts between persons and agents of a hidden and a visible
// project, posts that such an agent writes for a person, and an answer to each of those, all of them kept as a message and as a comment,
// and for each the event of its creation and that of a delivery. Every reader gets from the log the events of the posts whose message its
// own route gives them, and no other. Nobody gets the event of a post that no row holds. One answer stands behind a hidden agent's post
// that answers a visible agent's conversation, and another behind a visible post that answers a hidden agent's: an outsider reads the
// first and not the second. Controls: an outsider, an agent on the visible project and the agent that most posts are addressed to may read
// some of the messages and not all, and a member on the hidden project's list and an agent of theirs on it may read all of them.
//
// An open socket, which asks in the database role of requests, gives each reader the same events of each post, with one exception: row
// security hides what a hidden agent wrote from the agent that it is addressed to, and the answers in a conversation that it began, so
// that agent's socket gives none of those.
func TestTheLogShowsADirectConversationToWhoMayReadItsMessage(t *testing.T) {
	t.Parallel()
	const seen, other = "session-in-seen-0001", "session-in-seen-0002"
	var roles storetest.RequestRoles
	f := routedrives.NewSightFixtureServing(t, besideRequests(t, &roles, storetest.Request, api.RegisterForTest))
	apitest.SeedExec(t, f.Rig.Database, "record the project of the hidden agent", `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, $2, true)
		on conflict (id) do update set project_key = excluded.project_key, placed_by_broker = excluded.placed_by_broker`, f.HiddenSession, f.Hidden.Key)
	for _, session := range []string{seen, other} {
		apitest.SeedExec(t, f.Rig.Database, "place "+session, `insert into session_projects (session_id, project_key) values ($1, $2)`, session, f.Seen.Key)
	}
	for session, person := range map[string]string{seen: apitest.SightOutsider, other: apitest.SightOutsider, f.HiddenSession: apitest.SightControl} {
		apitest.SeedExec(t, f.Rig.Database, "tie "+session+" to its owner", `insert into session_owners (session_id, login) values ($1, $2)`, session, person)
	}
	type conversation struct {
		author, target, by, id, comment string
		answers                         int
	}
	conversations := []conversation{
		{author: "person:alice", target: "session:" + f.HiddenSession}, {author: "person:" + apitest.SightOutsider, target: "session:" + f.HiddenSession},
		{author: "person:alice", target: "session:" + seen}, {author: "person:" + apitest.SightOutsider, target: "session:" + seen},
		{author: "session:" + other, target: "session:" + seen}, {author: "session:" + f.HiddenSession, target: "session:" + seen},
		{author: "person:alice", target: "session:" + seen, by: f.HiddenSession}, {author: "person:alice", target: "session:" + seen, by: other},
		{author: "person:alice", target: "session:" + seen, answers: 6}, {author: "person:alice", target: "session:" + seen, answers: 7},
		{author: "person:alice", target: "session:" + seen, by: f.HiddenSession, answers: 2}, {author: "person:alice", target: "session:" + seen, answers: 10},
		{author: "person:alice", target: "session:" + seen, answers: 8},
	}
	after := apitest.EventHead(t, f.Rig.Database)
	var planted []plantedEvent
	for index := range conversations {
		talk := &conversations[index]
		session := strings.TrimPrefix(talk.target, "session:")
		var answeredMessage, answeredComment *string
		if talk.answers > 0 {
			first := &conversations[talk.answers]
			answeredMessage, answeredComment = &first.id, &first.comment
		}
		talk.id = plantMessageBy(t, f, talk.by, answeredMessage, talk.author, talk.target)
		talk.comment = plantDirectCommentBy(t, f, talk.by, answeredComment, talk.author, session)
		planted = append(planted,
			plantedEvent{kind: "message.created", payload: map[string]any{"id": talk.id, "target": talk.target, "body": "A note"}},
			plantedEvent{kind: "message.delivery", payload: map[string]any{"message_id": talk.id, "target": talk.target}},
			plantedEvent{kind: "comment.created", payload: map[string]any{"id": talk.comment, "direct_session_id": session, "body": "A note"}},
			plantedEvent{kind: "comment.delivery", payload: map[string]any{"comment_id": talk.comment, "target": talk.target}})
	}
	nobodys := len(planted)
	planted = append(planted, plantedEvent{kind: "comment.created", payload: map[string]any{"id": uuid.NewString(), "direct_session_id": seen, "body": "A note"}})
	plantEvents(t, f, planted)
	last := []plantedEvent{{name: "an event of the visible issue", issue: f.Seen.Issue, kind: "comment.created", payload: map[string]any{}}}
	plantEvents(t, f, last)
	server := httptest.NewServer(f.Rig.Handler)
	testcleanup.Add(t, server.Close)
	const addressed, seeEveryProject = 2, 3
	standsOnHidden := func(talk conversation) bool {
		first := talk
		for first.answers > 0 {
			first = conversations[first.answers]
		}
		return slices.ContainsFunc([]conversation{talk, first}, func(post conversation) bool {
			return post.by == f.HiddenSession || post.author == "session:"+f.HiddenSession
		})
	}
	for index, reader := range []eventReader{
		personReader(t, apitest.SightOutsider), agentReader(t, f, f.Seen.Key), sessionReader(t, f, seen, f.Seen.Key),
		personReader(t, apitest.SightControl), agentReader(t, f, f.Hidden.Key),
	} {
		_, rows := eventRows(t, f, fmt.Sprintf("/api/v1/events/log?after=%d", after), reader)
		readable := 0
		for at, talk := range conversations {
			path := "/api/v1/messages/" + talk.id
			response := readEventList(t, f, path, reader)
			reads := response.Code == http.StatusOK
			if reads {
				readable++
			} else if response.Code != http.StatusNotFound {
				t.Errorf("%s as %s answers %d: %s", path, reader.name, response.Code, response.Body)
			}
			for _, event := range planted[4*at : 4*at+4] {
				if _, held := rows[event.id]; held != reads {
					t.Errorf("the log gives %s the %s of the message of %s to %s: %t, and the message's route gives it: %t", reader.name, event.kind, talk.author, talk.target, held, reads)
				}
			}
		}
		for _, event := range planted[nobodys:] {
			if _, held := rows[event.id]; held {
				t.Errorf("the log gives %s a post that no row holds: %s", reader.name, rows[event.id])
			}
		}
		if all := index >= seeEveryProject; readable == 0 || (readable == len(conversations)) != all {
			t.Errorf("%s reads %d of %d messages, so the comparison proves nothing", reader.name, readable, len(conversations))
		}
		socket := openEventSocket(t, f, server, reader)
		testserver.SubscribeEvents(t, socket.SocketClient, "events", &after)
		given := socket.through(t, last[0])
		for at, event := range planted {
			_, held := rows[event.id]
			excused := index == addressed && at < nobodys && standsOnHidden(conversations[at/4])
			if given[event.id] != held && (given[event.id] || !excused) {
				t.Errorf("%s gives event %d, a %s of post %d: %t, and the log gives it: %t", socket.reader, event.id, event.kind, at/4, given[event.id], held)
			}
		}
	}
	roles.Require(t, "with row security on", store.RequestRole)
}

// TestAnAgentWithoutThePersonScopeReadsNoConversationWithAnotherPersonsHiddenAgent has an agent write for its person to an agent of a
// hidden project, once to one of that person and once to somebody else's. Its token names the person and lacks the person scope. The log
// gives it the first message and not the second, and so does an open socket, which asks in the database role of requests. The row that
// says whose agent the hidden one is, is hidden there too.
func TestAnAgentWithoutThePersonScopeReadsNoConversationWithAnotherPersonsHiddenAgent(t *testing.T) {
	t.Parallel()
	const writer, own = "session-that-writes-01", "session-of-the-same-person"
	var roles storetest.RequestRoles
	f := routedrives.NewSightFixtureServing(t, besideRequests(t, &roles, storetest.Request, api.RegisterForTest))
	for _, session := range []string{own, f.HiddenSession} {
		apitest.SeedExec(t, f.Rig.Database, "place "+session+" on the hidden project", `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, $2, true)
			on conflict (id) do update set project_key = excluded.project_key, placed_by_broker = excluded.placed_by_broker`, session, f.Hidden.Key)
	}
	for session, person := range map[string]string{writer: apitest.SightOutsider, own: apitest.SightOutsider, f.HiddenSession: apitest.SightControl} {
		apitest.SeedExec(t, f.Rig.Database, "tie "+session+" to its owner", `insert into session_owners (session_id, login) values ($1, $2)`, session, person)
	}
	after := apitest.EventHead(t, f.Rig.Database)
	var planted []plantedEvent
	for _, target := range []string{own, f.HiddenSession} {
		message := plantMessageBy(t, f, writer, nil, "person:"+apitest.SightOutsider, "session:"+target)
		planted = append(planted, plantedEvent{name: "a message to " + target, kind: "message.created",
			payload: map[string]any{"id": message, "target": "session:" + target, "body": "A note"}})
	}
	plantEvents(t, f, planted)
	last := []plantedEvent{{name: "an event of the visible issue", issue: f.Seen.Issue, kind: "comment.created", payload: map[string]any{}}}
	plantEvents(t, f, last)
	reader := tokenReaderAs(t, f, writer, apitest.SightOutsider, func(jkt string) ciphertoken.Introspection { return apitest.ConsentedToken(jkt, model.ScopeP0) }, f.Seen.Key)
	_, rows := eventRows(t, f, fmt.Sprintf("/api/v1/events/log?after=%d", after), reader)
	server := httptest.NewServer(f.Rig.Handler)
	testcleanup.Add(t, server.Close)
	socket := openEventSocket(t, f, server, reader)
	testserver.SubscribeEvents(t, socket.SocketClient, "events", &after)
	given := socket.through(t, last[0])
	for at, event := range planted {
		_, held := rows[event.id]
		if want := at == 0; held != want || given[event.id] != want {
			t.Errorf("%s: the log gives it: %t, and the socket gives it: %t, want %t from both", event.name, held, given[event.id], want)
		}
	}
	roles.Require(t, "with row security on", store.RequestRole)
}

// TestAnEventGivesTheActorThatTheWorkflowAnswerGives has an agent whose actor names a hidden project take a visible child to todo, and
// close another. An agent whose token names only the visible project reads both answers, as Legion's daemon does before it starts or
// ends the child: the event by its id, and who changed the status in the workflow answer. Both give the agent itself. The daemon
// takes neither change where the two differ, so an answer that hides the actor of an event starts no child.
func TestAnEventGivesTheActorThatTheWorkflowAnswerGives(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
	daemon := agentReader(t, f, f.Seen.Key)
	for kind, status := range map[string]string{"issue.updated": "todo", "issue.closed": "done"} {
		child := apitest.CreatedIssue(t, "file a visible child", f.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": f.Seen.Key, "title": "A child to be " + status, "parent": f.Seen.Issue, "force": true})).Key
		changed := []plantedEvent{{
			name: "the change to " + status, issue: child, kind: kind, actor: map[string]any{"kind": "session", "id": f.HiddenSession, "project": f.Hidden.Key},
			payload: map[string]any{"key": child, "status": status, "changed": []string{"status"}},
		}}
		plantEvents(t, f, changed)
		apitest.SeedExec(t, f.Rig.Database, "change the child to "+status,
			`update issues set status = $2, last_seq = 1000, closed_at = case when $2 = 'done' then now() end where key = $1`, child, status)
		type actor struct {
			Kind string `json:"kind"`
			ID   string `json:"id"`
		}
		_, rows := eventRows(t, f, fmt.Sprintf("/api/v1/issues/%s/events?ids=%d", child, changed[0].id), daemon)
		var event struct{ Actor actor }
		if err := json.Unmarshal([]byte(rows[changed[0].id]), &event); err != nil {
			t.Fatalf("read %s by its id: %v in %v", changed[0].name, err, rows)
		}
		response := readEventList(t, f, "/api/v2/issues/"+child+"/workflow", daemon)
		apitest.RequireTaken(t, "read the workflow of "+child, response, http.StatusOK)
		answer := apitest.DecodeBody[struct {
			People struct {
				Status struct {
					Changed struct{ Actor actor } `json:"changed"`
				} `json:"status"`
			} `json:"people"`
		}](t, response).People.Status.Changed
		if event.Actor != answer.Actor || event.Actor.Kind != "session" || event.Actor.ID != f.HiddenSession {
			t.Errorf("%s: the event gives %+v and the workflow answer %+v, want the agent %s of both", changed[0].name, event.Actor, answer.Actor, f.HiddenSession)
		}
	}
}

func citedIDs(t *testing.T, row string) (ids []string) {
	t.Helper()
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
	for _, entry := range cited.Payload.Changed {
		ids = append(ids, entry.ID)
	}
	return ids
}

// TestAnEventKeepsTheVisibleOneOfTwoDocumentsThatItCites plants, on a visible issue and on a visible document, an event that cites a
// hidden and a visible document: once with the project that Dispatch stores beside each, and once in the older form without it. An
// outsider, a limited member and an agent on another project get the visible one alone from the lists of that issue and that document.
// Control: a member on the hidden project's list gets both, and so does an agent of theirs on it.
func TestAnEventKeepsTheVisibleOneOfTwoDocumentsThatItCites(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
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
	unseen := []eventReader{personReader(t, apitest.SightOutsider), personReader(t, apitest.SightRestricted), agentReader(t, f, f.Seen.Key)}
	seen := []eventReader{personReader(t, apitest.SightControl), agentReader(t, f, f.Hidden.Key)}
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
				ids, want := citedIDs(t, row), []string{f.Seen.Document}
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

// TestAnEventKeepsTheVisibleItemsThatTellNoProject plants on a visible issue an event that cites items by their ids alone, each once of
// the hidden and once of the visible side: a question on a project's document, the file of an agent and a passage of that file. An
// outsider, a limited member and an agent on another project get the visible ones alone, from the lists of that issue and from an open
// socket. Controls: the member on the hidden project's list gets them all, and so does an agent of theirs on it. The file of an agent of
// whom nothing tells the project or the person stays out for each reader, since nobody may read it.
func TestAnEventKeepsTheVisibleItemsThatTellNoProject(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
	const agent = "session-in-seen-0001"
	apitest.SeedExec(t, f.Rig.Database, "place the visible agent", `insert into session_projects (session_id, project_key) values ($1, $2)`, agent, f.Seen.Key)
	apitest.SeedExec(t, f.Rig.Database, "record the use of the visible agent", `insert into agent_sessions (id, person) values ($1, $2)
		on conflict (id) do update set person = excluded.person`, agent, apitest.SightRestricted)
	for session, person := range map[string]string{agent: apitest.SightRestricted, f.HiddenSession: apitest.SightControl} {
		apitest.SeedExec(t, f.Rig.Database, "tie "+session+" to its owner", `insert into session_owners (session_id, login) values ($1, $2)`, session, person)
	}
	fileOf := func(session string) string {
		id := uuid.NewString()
		apitest.SeedExec(t, f.Rig.Database, "store the file of "+session, `insert into artifacts (id, session_id, slug, name, kind, created_by)
			values ($1::uuid, $2, 'a-file', 'A file', 'image', jsonb_build_object('kind', 'session', 'id', $2::text))`, id, session)
		return id
	}
	cites := func(document, session, file string) []map[string]any {
		address := "dispatch://agent/" + session + "/artifact/a-file"
		return []map[string]any{
			{"kind": "ask", "id": plantDocumentQuestion(t, f, document), "artifact_id": document},
			{"kind": "artifact", "id": file, "ref": address},
			{"kind": "block", "id": file + "#b-part", "ref": address + "#b-part", "artifact_id": file},
		}
	}
	hidden, visible := cites(f.Hidden.Document, f.HiddenSession, f.HiddenFile), cites(f.Seen.Document, agent, fileOf(agent))
	const unknown = "session-of-nobody-0001"
	unread := []map[string]any{{"kind": "artifact", "id": fileOf(unknown), "ref": "dispatch://agent/" + unknown + "/artifact/a-file"}}
	var seenIDs, everyID []string
	for _, entry := range hidden {
		everyID = append(everyID, entry["id"].(string))
	}
	for _, entry := range visible {
		seenIDs = append(seenIDs, entry["id"].(string))
	}
	everyID = append(everyID, seenIDs...)
	planted := []plantedEvent{{name: "an event that cites them", issue: f.Seen.Issue, kind: "references.published",
		payload: map[string]any{"references_changed": slices.Concat(hidden, unread, visible)}}}
	after := apitest.EventHead(t, f.Rig.Database)
	plantEvents(t, f, planted)
	apitest.SeedExec(t, f.Rig.Database, "count the planted event", `update issues set last_seq = 2000 where key = $1`, f.Seen.Issue)
	server := httptest.NewServer(f.Rig.Handler)
	testcleanup.Add(t, server.Close)
	check := func(place, row string, want []string) {
		t.Helper()
		if ids := citedIDs(t, row); !slices.Equal(ids, want) {
			t.Errorf("%s cites %v, want %v: %s", place, ids, want, row)
		}
	}
	lists := func(reader eventReader, want []string) {
		t.Helper()
		for _, base := range []string{"/api/v1", "/api/v2"} {
			path := base + "/issues/" + f.Seen.Issue + "/events?after=999"
			_, listed := eventRows(t, f, path, reader)
			check(path+" as "+reader.name, listed[planted[0].id], want)
		}
	}
	for _, row := range []struct {
		reader eventReader
		want   []string
	}{
		{personReader(t, apitest.SightOutsider), seenIDs},
		{personReader(t, apitest.SightRestricted), seenIDs},
		{agentReader(t, f, f.Seen.Key), seenIDs},
		{personReader(t, apitest.SightControl), everyID},
		{agentReader(t, f, f.Hidden.Key), everyID},
	} {
		lists(row.reader, row.want)
		socket := openEventSocket(t, f, server, row.reader)
		testserver.SubscribeEvents(t, socket.SocketClient, "events", &after)
		check(socket.reader, socket.next(t, namingEvent{plantedEvent: planted[0]}), row.want)
	}
}

// TestAHiddenChildLeavesItsPlaceInItsParentsList puts a hidden issue under a visible one, changes its status and takes it out again.
// The parent's list gives an outsider, a limited member and an agent on another project as many events under the same numbers as it
// gives a member who sees the child, since a reader such as Legion's daemon refuses a gap. In place of the child's three events stands
// each time the same row, which tells nothing of the child. exclude_types takes such a row by its own type alone, also from the total, so a
// reader does not learn which event it stands for. Controls: a member on the hidden project's list gets the three events as they are and no such row, an
// agent of theirs on it does too, and a visible child's event stays as it is for everyone.
func TestAHiddenChildLeavesItsPlaceInItsParentsList(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
	parent := f.Seen.Issue
	const words = "A child that nobody outside may know of"
	child := apitest.CreatedIssue(t, "file a hidden child", f.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": f.Hidden.Key, "title": words, "force": true})).Key
	for _, change := range []map[string]any{{"parent": parent}, {"status": "in_progress"}, {"parent": nil}} {
		apitest.RequireTaken(t, "change the hidden child", f.Rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child, change), http.StatusOK)
	}
	visible := apitest.CreatedIssue(t, "file a visible child", f.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": f.Seen.Key, "title": "A visible child", "force": true})).Key
	apitest.RequireTaken(t, "put it under the parent", f.Rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+visible, map[string]any{"parent": parent}), http.StatusOK)
	testserver.SettleServed(t, f.Rig.Served)
	type row struct {
		ID       int64          `json:"id"`
		Seq      int64          `json:"seq"`
		Type     string         `json:"type"`
		Created  string         `json:"created_at"`
		Issue    *string        `json:"issue_key"`
		Artifact *string        `json:"artifact_id"`
		Project  string         `json:"project"`
		Notify   bool           `json:"notify"`
		Actor    map[string]any `json:"actor"`
		Payload  map[string]any `json:"payload"`
	}
	read := func(path string, reader eventReader) []row {
		t.Helper()
		ids, rows := eventRows(t, f, path, reader)
		out := make([]row, len(ids))
		for index, id := range ids {
			if err := json.Unmarshal([]byte(rows[id]), &out[index]); err != nil {
				t.Fatal(err)
			}
		}
		return out
	}
	names := func(rows []row) (kinds []string) {
		for _, event := range rows {
			kinds = append(kinds, event.Type)
		}
		return kinds
	}
	stands := func(event row) row {
		return row{
			ID: event.ID, Seq: event.Seq, Type: contracts.DispatchWithheldEvent, Created: event.Created, Issue: event.Issue, Project: event.Project,
			Actor: map[string]any{"kind": "system", "id": "dispatch"}, Payload: map[string]any{},
		}
	}
	lists := func(base string) (member, others []row, hidden int64) {
		t.Helper()
		member = read(base+"/issues/"+parent+"/events", personReader(t, apitest.SightControl))
		others = slices.Clone(member)
		var kinds []string
		for index, event := range member {
			if key, _ := event.Payload[contracts.DispatchChildKeyField].(string); strings.HasPrefix(key, f.Hidden.Key+"-") {
				kinds, others[index], hidden = append(kinds, event.Type), stands(event), event.ID
			}
		}
		slices.Sort(kinds)
		if want := []string{contracts.DispatchChildAdded, contracts.DispatchChildRemoved, contracts.DispatchChildStatus}; !slices.Equal(kinds, want) {
			t.Fatalf("the member gets %v of the hidden child from %s, want %v", kinds, base, want)
		}
		if slices.Contains(names(member), contracts.DispatchWithheldEvent) || !strings.Contains(fmt.Sprint(member), visible) {
			t.Fatalf("the member does not get the events of both children from %s as they are: %+v", base, member)
		}
		return member, others, hidden
	}
	type answer struct {
		member, others []row
		hidden         int64
	}
	answers := map[string]answer{}
	for _, base := range []string{"/api/v1", "/api/v2"} {
		member, others, hidden := lists(base)
		answers[base] = answer{member, others, hidden}
	}
	unseen := []eventReader{
		personReader(t, apitest.SightOutsider), personReader(t, apitest.SightRestricted), agentReader(t, f, f.Seen.Key), tokenReader(t, f, apitest.LiveNamedToken, f.Seen.Key),
	}
	seen := []eventReader{personReader(t, apitest.SightControl), agentReader(t, f, f.Hidden.Key)}
	place := func(rows []row, kept func(row) bool) []row {
		return slices.DeleteFunc(slices.Clone(rows), func(event row) bool { return !kept(event) })
	}
	same := func(path string, reader eventReader, got, want []row) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s as %s gives\n%+v\nwant\n%+v", path, reader.name, got, want)
		}
	}
	for index, reader := range slices.Concat(unseen, seen) {
		var rows []row
		for _, base := range []string{"/api/v2", "/api/v1"} {
			answer := answers[base]
			if rows = answer.others; index >= len(unseen) {
				rows = answer.member
			}
			path, first := base+"/issues/"+parent+"/events", answer.member[0].ID
			same(path, reader, read(path, reader), rows)
			ids := fmt.Sprintf("?ids=%d,%d", answer.hidden, first)
			same(path+ids, reader, read(path+ids, reader), place(rows, func(event row) bool { return event.ID == answer.hidden || event.ID == first }))
			for _, kind := range slices.Concat(contracts.DispatchChildEventTypes(), []string{contracts.DispatchWithheldEvent, "issue.created"}) {
				path, want := path+"?exclude_types="+kind, place(rows, func(event row) bool { return event.Type != kind })
				same(path, reader, read(path, reader), want)
				if base == "/api/v1" {
					continue
				}
				path += "&limit=1"
				counted := apitest.DecodeBody[struct {
					Total int `json:"total"`
				}](t, readEventList(t, f, path, reader))
				if counted.Total != len(want) {
					t.Errorf("%s as %s counts %d events, want %d", path, reader.name, counted.Total, len(want))
				}
			}
		}
		if reader.name == apitest.SightRestricted {
			continue
		}
		path := "/api/v2/events/pages?events_limit=100&issue=" + parent
		response := readEventList(t, f, path, reader)
		apitest.RequireTaken(t, path+" as "+reader.name, response, http.StatusOK)
		pages := apitest.DecodeBody[struct {
			Pages []struct {
				Events []row `json:"events"`
			} `json:"pages"`
		}](t, response).Pages
		if len(pages) != 1 || len(pages[0].Events) != len(rows) {
			t.Errorf("%s as %s gives %s, want one page of %d events", path, reader.name, response.Body, len(rows))
			continue
		}
		for index, event := range pages[0].Events {
			if of := rows[len(rows)-1-index]; event.Seq != of.Seq || event.Type != of.Type || (of.Type == contracts.DispatchWithheldEvent && !reflect.DeepEqual(event.Actor, of.Actor)) {
				t.Errorf("%s as %s gives the event %+v at place %d, want %+v", path, reader.name, event, index, of)
			}
		}
	}
}

// TestTheLogTellsOfAVisibleChildByItsOwnEvents changes the status of a visible issue under a hidden parent, takes it out from under
// the parent and puts it back. An outsider and an agent on another project get none of the parent's events of these changes, and for
// each of them an event of the issue itself, which does not name the parent. Control: a member on the hidden project's list gets the
// parent's three events too, and so does an agent of theirs on it.
func TestTheLogTellsOfAVisibleChildByItsOwnEvents(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
	unseen := []eventReader{personReader(t, apitest.SightOutsider), agentReader(t, f, f.Seen.Key)}
	seen := []eventReader{personReader(t, apitest.SightControl), agentReader(t, f, f.Hidden.Key)}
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
