//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestEventLogsKeepHiddenProjectsOutOfPresentAndPastPages(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	after := apitest.EventHead(t, rig.Database)
	visible := rig.Issue(t, apitest.BrokerTestProject, "Visible log history", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Hidden log history", nil)
	document := testserver.CreateProjectDocument(t, rig.Handler, apitest.PrivateTestProject, "Hidden document history", "Private document words.")
	tx, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	records := []model.Event{
		{
			Type: model.PlanRecordedEventType, Actor: model.Actor{Kind: "session", ID: core.LegionDaemonSessionOfForTest(hidden)},
			Payload: model.PlanRecordedEventPayload{
				PlanRecord: model.PlanRecord{ID: "840ac691-2a06-4a34-8b1f-c855040fd621", Issue: hidden, Generation: 1, Source: "default", ArtifactID: &document.ID},
				Changed:    []string{"issue", "generation", "source"},
			},
		},
		{
			Type: model.StepRecordedEventType, Actor: model.Actor{Kind: "session", ID: core.LegionDaemonSessionOfForTest(hidden)},
			Payload: model.StepRecordedEventPayload{
				StepRecord: model.StepRecord{
					ID: "ecc45d22-b37c-442f-88dd-dd6755108788", Issue: hidden, Task: "default", Step: 1, Kind: "step", Role: "implementer",
					Session: core.LegionDaemonSessionOfForTest(hidden), RatingReason: new("Keep this unrelated record detail."),
				},
				Changed: []string{"issue", "role"},
			},
		},
	}
	for i := range records {
		records[i], err = rig.Deps.Events.Append(t.Context(), tx, records[i])
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	type recordRow struct {
		ID      int64           `json:"id"`
		Actor   model.Actor     `json:"actor"`
		Payload json.RawMessage `json:"payload"`
	}
	storedRecords := func() []recordRow {
		t.Helper()
		stored := make([]recordRow, len(records))
		for i, record := range records {
			var actor []byte
			if err := rig.Database.Pool.QueryRow(t.Context(), `select id, actor, payload::text from events where id = $1`,
				record.ID).Scan(&stored[i].ID, &actor, &stored[i].Payload); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(actor, &stored[i].Actor); err != nil {
				t.Fatal(err)
			}
		}
		return stored
	}
	before := storedRecords()
	child := rig.Issue(t, apitest.PrivateTestProject, "Hidden child history", nil)
	apitest.RequireTaken(t, "link the private child to the visible parent",
		rig.AsPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"parent": visible}), http.StatusOK)
	marker := rig.Issue(t, apitest.BrokerTestProject, "Visible log horizon", nil)
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, "restricted-event-reader@example.com", "restricted", apitest.BrokerTestProject)
	testserver.SettleServed(t, rig.Served)
	cut := apitest.DatabaseCut(t, rig.Database)
	rig.MakePrivate(t)
	apitest.AwaitDatabasePast(t, rig.Database, cut.Time())
	later := rig.Issue(t, apitest.BrokerTestProject, "Visible history after the cut", nil)
	testserver.SettleServed(t, rig.Served)
	readers := []struct {
		name   string
		get    func(string) *httptest.ResponseRecorder
		inside bool
	}{
		{"project owner", func(path string) *httptest.ResponseRecorder {
			return rig.AsPerson(t, http.MethodGet, path, nil)
		}, true},
		{"full outsider", func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "bob")
		}, false},
		{"project credential", func(path string) *httptest.ResponseRecorder {
			return rig.Send(t, apitest.ScopedToken, http.MethodGet, path, nil)
		}, false},
		{"restricted member", func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, "restricted-event-reader@example.com")
		}, false},
	}
	for _, route := range []struct {
		path string
		past bool
	}{{"/api/v1/events/log", false}, {"/api/v2/events", false}, {"/api/v1/events/log", true}} {
		for _, reader := range readers {
			name := fmt.Sprintf("%s past=%t %s", route.path, route.past, reader.name)
			t.Run(name, func(t *testing.T) {
				path := fmt.Sprintf("%s?after=%d&limit=1000", route.path, after)
				if route.past {
					path = testserver.WithAsOf(t, path, cut)
				}
				response := reader.get(path)
				apitest.RequireTaken(t, "read the protected event log", response, http.StatusOK)
				var events []apitest.EventLogRow
				if route.path == "/api/v2/events" {
					events = apitest.DecodeBody[struct {
						Items []apitest.EventLogRow `json:"items"`
					}](t, response).Items
				} else {
					events = apitest.DecodeBody[[]apitest.EventLogRow](t, response)
				}
				issues := map[string]bool{}
				sawDocument, sawChild := false, false
				for _, event := range events {
					if event.IssueKey != nil {
						issues[*event.IssueKey] = true
					}
					sawDocument = sawDocument || event.ArtifactID != nil && *event.ArtifactID == document.ID
					if event.Type == "child.added" {
						sawChild = true
						if event.IssueKey == nil || *event.IssueKey != visible || event.Project != apitest.BrokerTestProject {
							t.Fatalf("child event lost its visible parent owner: %+v", event)
						}
					}
				}
				if !issues[visible] || !issues[marker] || issues[later] == route.past {
					t.Fatalf("visible events or cut differ: issues=%v past=%t body=%s", issues, route.past, response.Body)
				}
				if issues[hidden] != reader.inside || issues[child] != reader.inside || sawDocument != reader.inside || sawChild != reader.inside {
					t.Fatalf("project visibility differs: private issue=%t child=%t document=%t child event=%t inside=%t body=%s",
						issues[hidden], issues[child], sawDocument, sawChild, reader.inside, response.Body)
				}
				var recordRows []recordRow
				if route.path == "/api/v2/events" {
					recordRows = apitest.DecodeBody[struct {
						Items []recordRow `json:"items"`
					}](t, response).Items
				} else {
					recordRows = apitest.DecodeBody[[]recordRow](t, response)
				}
				for _, record := range before {
					found := false
					for _, event := range recordRows {
						if event.ID != record.ID {
							continue
						}
						found = true
						var fields, original map[string]any
						if err := json.Unmarshal(event.Payload, &fields); err != nil {
							t.Fatalf("decode projected record %d payload %s: %v", event.ID, event.Payload, err)
						}
						if err := json.Unmarshal(record.Payload, &original); err != nil {
							t.Fatal(err)
						}
						if reader.inside {
							if !event.Actor.SameAs(record.Actor) || !reflect.DeepEqual(fields, original) {
								t.Fatalf("authorized reader lost record identity or payload: %+v payload=%s want=%s", event.Actor, event.Payload, record.Payload)
							}
						}
					}
					if found != reader.inside {
						t.Fatalf("private issue record %d visible=%t, want %t: %s", record.ID, found, reader.inside, response.Body)
					}
				}
				if !reader.inside {
					for _, secret := range []string{hidden, child, document.ID, "Hidden document history", "Private document words."} {
						if strings.Contains(response.Body.String(), secret) {
							t.Fatalf("event page disclosed %q: %s", secret, response.Body)
						}
					}
				}
				if route.past && response.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
					t.Fatalf("historical event page has no cut header: %v", response.Header())
				}
			})
		}
	}
	for _, version := range []string{"v1", "v2"} {
		for _, reader := range readers {
			t.Run(version+" document "+reader.name, func(t *testing.T) {
				path := "/api/" + version + "/artifacts/" + document.ID + "/events"
				response := reader.get(path)
				if reader.inside {
					apitest.RequireTaken(t, "read the private document's event history", response, http.StatusOK)
					if !strings.Contains(response.Body.String(), "artifact.created") {
						t.Fatalf("document history lost its creation event: %s", response.Body)
					}
					return
				}
				missing := reader.get("/api/" + version + "/artifacts/00000000-0000-4000-8000-0000000000ff/events")
				if response.Code != http.StatusNotFound || missing.Code != response.Code ||
					apitest.DecodeBody[core.ErrorBodyForTest](t, response).Code != apitest.DecodeBody[core.ErrorBodyForTest](t, missing).Code {
					t.Fatalf("hidden document differs from missing: hidden=%d %s missing=%d %s",
						response.Code, response.Body, missing.Code, missing.Body)
				}
			})
		}
	}
	for i, record := range storedRecords() {
		if !record.Actor.SameAs(before[i].Actor) || string(record.Payload) != string(before[i].Payload) {
			t.Fatalf("event projection rewrote stored history: %+v payload=%s before=%s", record.Actor, record.Payload, before[i].Payload)
		}
	}
}

func keyRowsAsTheyAreWritten(t *testing.T, database *store.Store) {
	t.Helper()
	endSessionFill(t, database)
	apitest.SeedExec(t, database, "a complete record of who used each session", `insert into session_history_complete (complete_from) values ('-infinity')`)
	var tables []string
	for name, class := range store.RowSecurityClasses {
		if class.Writer {
			tables = append(tables, name)
		}
	}
	apitest.SeedExec(t, database, "the begun fill of each table of written rows", `insert into key_fills (table_name, started_at) select unnest($1::text[]), now()`, tables)
}

func TestEventLogUsesPersonPartiesNotTheAddressedSession(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: listener.Server.URL})
	keyRowsAsTheyAreWritten(t, rig.Database)
	const recipient = "event-party-recipient"
	const words = "An unplaced conversation's party-owned words."
	apitest.SeedExec(t, rig.Database, "an unplaced shared recipient", `insert into agent_sessions (id, person) values ($1, null)`, recipient)
	id := testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, "/api/v1/agents/"+recipient+"/messages", map[string]any{
		"body": words, "delivery": "btw",
	}))
	limitMember(t, rig.Database, "alice", apitest.BrokerTestProject)
	limitMember(t, rig.Database, "bob", apitest.BrokerTestProject)
	testserver.SettleServed(t, rig.Served)
	for _, person := range []string{"alice", "bob", ""} {
		ctx := store.WithViewer(t.Context(), store.Viewer{Person: person, Sees: []string{apitest.BrokerTestProject}})
		var role string
		var count int
		err := rig.Served.Deps.Store.Pool.QueryRow(ctx, `
			select current_user::text, count(*) from events
			where type = 'message.created' and payload ->> 'id' = $1
		`, id).Scan(&role, &count)
		want := 0
		if person == "alice" {
			want = 1
		}
		if err != nil || role != store.RequestRole || count != want {
			t.Fatalf("raw event party %q: role=%q count=%d error=%v, want %s and %d", person, role, count, err, store.RequestRole, want)
		}
	}
	for _, path := range []string{"/api/v1/events/log", "/api/v2/events"} {
		for _, person := range []string{"alice", "bob"} {
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, person)
			apitest.RequireTaken(t, "read the party-owned event log", response, http.StatusOK)
			if visible := strings.Contains(response.Body.String(), words); visible != (person == "alice") {
				t.Fatalf("%s as %s: party event visible=%t: %s", path, person, visible, response.Body)
			}
			if person == "bob" && strings.Contains(response.Body.String(), id) {
				t.Fatalf("nonparty event log disclosed the message id: %s", response.Body)
			}
		}
	}
}

// TestAPersonsAgentReadsNoTalkWithAnotherPersonsAgent: a person writes to their own agent and to an agent that acts for
// somebody else, and neither agent has a project. The person's browser lists both messages. Their agent's token lists the
// first alone, also where the person is a limited member, who does not see for whom the other agent acts. A walk with one event
// a page gives each event of the whole list once, so the message that is left out takes no place of an offset.
func TestAPersonsAgentReadsNoTalkWithAnotherPersonsAgent(t *testing.T) {
	t.Parallel()
	listener := apitest.NewRoleRouteListener(t)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: listener.Server.URL})
	keyRowsAsTheyAreWritten(t, rig.Database)
	const othersAgent = "agent-of-another-person"
	apitest.SeedExec(t, rig.Database, "the other person's agent", `insert into agent_sessions (id, person) values ($1, 'erin')`, othersAgent)
	apitest.SeedExec(t, rig.Database, "for whom the other agent acts", `insert into session_owners (session_id, login) values ($1, 'erin')`, othersAgent)
	rig.MakePrivate(t)
	for _, reader := range []struct{ person, access string }{{"carol", "full"}, {"dave", "restricted"}} {
		t.Run(reader.access, func(t *testing.T) {
			ownAgent := "agent-of-" + reader.person
			apitest.SeedExec(t, rig.Database, "the reader's agent", `insert into agent_sessions (id, person) values ($1, $2)`, ownAgent, reader.person)
			apitest.SeedExec(t, rig.Database, "for whom the reader's agent acts", `insert into session_owners (session_id, login) values ($1, $2)`, ownAgent, reader.person)
			testserver.SeedMember(t, rig.Database, rig.Deps, reader.person, "full", "")
			toOwn, toOther := "To my own agent, from "+reader.person, "To another person's agent, from "+reader.person
			before := apitest.EventHead(t, rig.Database)
			for _, message := range [][2]string{{ownAgent, toOwn}, {othersAgent, toOther}, {ownAgent, toOwn}, {ownAgent, toOwn}} {
				apitest.RequireTaken(t, "write to "+message[0], apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/agents/"+message[0]+"/messages",
					map[string]any{"body": message[1], "delivery": "btw"}, reader.person), http.StatusCreated)
			}
			if reader.access == "restricted" {
				limitMember(t, rig.Database, reader.person, apitest.BrokerTestProject)
			}
			testserver.SettleServed(t, rig.Served)
			grant := map[string]any{"name": "their agent", "scopes": []string{}}
			if reader.access == "restricted" {
				grant["projects"] = []string{apitest.BrokerTestProject}
			}
			minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/me/agent-tokens", grant, reader.person)
			apitest.RequireTaken(t, "mint the token of "+reader.person+"'s agent", minted, http.StatusCreated)
			token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
			for _, path := range []string{"/api/v1/events/log?limit=1000", "/api/v2/events?limit=1000"} {
				browser := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, reader.person)
				apitest.RequireTaken(t, path, browser, http.StatusOK)
				if text := browser.Body.String(); !strings.Contains(text, toOwn) || !strings.Contains(text, toOther) {
					t.Errorf("%s in the browser lacks a message that %s wrote: %s", path, reader.person, text)
				}
				agent := apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, token)
				apitest.RequireTaken(t, path, agent, http.StatusOK)
				if text := agent.Body.String(); !strings.Contains(text, toOwn) || strings.Contains(text, toOther) {
					t.Errorf("%s for the agent of %s: lists the message to its person's agent: %t; to the other person's agent: %t",
						path, reader.person, strings.Contains(text, toOwn), strings.Contains(text, toOther))
				}
			}
			page := func(limit, offset int) []int64 {
				t.Helper()
				path := fmt.Sprintf("/api/v2/events?after=%d&limit=%d&offset=%d", before, limit, offset)
				response := apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, token)
				apitest.RequireTaken(t, path, response, http.StatusOK)
				var ids []int64
				for _, event := range apitest.DecodeBody[struct {
					Items []struct {
						ID int64 `json:"id"`
					} `json:"items"`
				}](t, response).Items {
					ids = append(ids, event.ID)
				}
				return ids
			}
			whole, walked := page(1000, 0), []int64{}
			for offset := range whole {
				walked = append(walked, page(1, offset)...)
			}
			if len(whole) < 3 || !slices.Equal(walked, whole) || len(page(1, len(whole))) != 0 || len(page(1, math.MaxInt64)) != 0 {
				t.Errorf("the agent of %s walks the events %v one at a time, and one page lists %v", reader.person, walked, whole)
			}
		})
	}
}

type beforeStatement struct {
	sql string
	act func()
}

type actsBetweenStatements struct {
	mu   sync.Mutex
	next []beforeStatement
}

func (tracer *actsBetweenStatements) start(acts ...beforeStatement) {
	tracer.mu.Lock()
	defer tracer.mu.Unlock()
	tracer.next = acts
}

func (tracer *actsBetweenStatements) left() int {
	tracer.mu.Lock()
	defer tracer.mu.Unlock()
	return len(tracer.next)
}

func (tracer *actsBetweenStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	tracer.mu.Lock()
	var act func()
	if len(tracer.next) != 0 && strings.Contains(data.SQL, tracer.next[0].sql) {
		act, tracer.next = tracer.next[0].act, tracer.next[1:]
	}
	tracer.mu.Unlock()
	if act != nil {
		act()
	}
	return ctx
}

func (*actsBetweenStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestALogPageThatReachesFurtherThanItsFirstReadIsAskedAgain: the log asks whose agents a page's talks are with before it reads the
// page. Between the two reads the person's agent passes to somebody else, so its talk leaves the page and the next one takes its
// place. That one is with another person's agent, and a limited member does not see for whom that agent acts. The person's browser
// lists both talks. The page is also read again where that talk is hidden before the log asks whose agent it is with.
func TestALogPageThatReachesFurtherThanItsFirstReadIsAskedAgain(t *testing.T) {
	t.Parallel()
	const person, own, others = "dave", "agent-of-dave", "agent-of-erin"
	for _, row := range []struct {
		route  string
		hidden bool
	}{{"/api/v1/events/log", false}, {"/api/v2/events", false}, {"/api/v1/events/log", true}, {"/api/v2/events", true}} {
		t.Run(fmt.Sprintf("%s/hidden before the question=%t", row.route, row.hidden), func(t *testing.T) {
			t.Parallel()
			route, tracer := row.route, &actsBetweenStatements{}
			rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: apitest.NewRoleRouteListener(t).Server.URL, Tracer: tracer})
			keyRowsAsTheyAreWritten(t, rig.Database)
			testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "")
			apitest.SeedExec(t, rig.Database, "the two agents", `insert into agent_sessions (id, person) values ($1, $2), ($3, 'erin')`, own, person, others)
			apitest.SeedExec(t, rig.Database, "for whom they act", `insert into session_owners (session_id, login) values ($1, $2), ($3, 'erin')`, own, person, others)
			before := apitest.EventHead(t, rig.Database)
			const toOwn, toOther = "To my own agent", "To the agent of another person"
			for _, message := range [][2]string{{own, toOwn}, {others, toOther}} {
				apitest.RequireTaken(t, "write to "+message[0], apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/agents/"+message[0]+"/messages",
					map[string]any{"body": message[1], "delivery": "btw"}, person), http.StatusCreated)
			}
			rig.MakePrivate(t)
			limitMember(t, rig.Database, person, apitest.BrokerTestProject)
			testserver.SettleServed(t, rig.Served)
			browser := func() string {
				t.Helper()
				response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, fmt.Sprintf("%s?after=%d&limit=100", route, before), nil, person)
				apitest.RequireTaken(t, "read the log in the browser", response, http.StatusOK)
				return response.Body.String()
			}
			if text := browser(); !strings.Contains(text, toOwn) || !strings.Contains(text, toOther) {
				t.Fatalf("the browser lacks a talk of the person: %s", text)
			}
			minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
				"name": "their agent", "scopes": []string{}, "projects": []string{apitest.BrokerTestProject},
			}, person)
			apitest.RequireTaken(t, "mint the token of the person's agent", minted, http.StatusCreated)
			token := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
			page := func() string {
				t.Helper()
				path := fmt.Sprintf("%s?after=%d&limit=1", route, before)
				response := apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, token)
				apitest.RequireTaken(t, path, response, http.StatusOK)
				return response.Body.String()
			}
			if first := page(); !strings.Contains(first, toOwn) {
				t.Fatalf("the first page lacks the talk with the person's own agent: %s", first)
			}
			acts := []beforeStatement{{core.EventSelectForTest, func() {
				apitest.SeedExec(t, rig.Database, "the person's agent passes to somebody else", `update session_owners set login = 'erin' where session_id = $1`, own)
			}}}
			if row.hidden {
				acts = append(acts, beforeStatement{api.ConversationsOnPageSQLForTest, func() {
					apitest.SeedExec(t, rig.Database, "the other agent goes to the private project", `update agent_sessions
						set project_key = $2, placed_by_broker = true, target_project_keys = array[$2] where id = $1`, others, apitest.PrivateTestProject)
					apitest.SeedExec(t, rig.Database, "its talk gets the keys of that project", `update events set target_project_keys = null
						where type like 'message.%' and coalesce(nullif(payload->>'thread_target', ''), payload->>'target') = 'session:' || $1`, others)
				}})
			}
			tracer.start(acts...)
			if second := page(); tracer.left() != 0 || strings.Contains(second, toOwn) || strings.Contains(second, toOther) {
				t.Fatalf("%d of the changes between two reads did not happen; want neither talk in %s", tracer.left(), second)
			}
			if after := browser(); strings.Contains(after, toOther) == row.hidden {
				t.Fatalf("the talk with the other agent is hidden from its person: %t, want %t: %s", !row.hidden, row.hidden, after)
			}
		})
	}
}

// TestEventRoutesRefuseAHiddenOwnerBeforeTheyReadTheLog: each event route that takes an issue or a document answers a hidden one
// as one that does not exist and sends the same statements for both, so neither the answer nor its time tells the two apart. A
// route whose path names the owner sends no read of the events then, and one for the project's owner. The route of many issues
// joins the events to the issues that the reader sees.
func TestEventRoutesRefuseAHiddenOwnerBeforeTheyReadTheLog(t *testing.T) {
	t.Parallel()
	sent := &testserver.RoundTrips{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: sent})
	testserver.SeedMember(t, rig.Database, rig.Deps, "bob", "full", "")
	limitMember(t, rig.Database, "dave", apitest.BrokerTestProject)
	issue := rig.Issue(t, apitest.PrivateTestProject, "A hidden issue", nil)
	document := testserver.CreateProjectDocument(t, rig.Handler, apitest.PrivateTestProject, "A hidden document", "# Hidden\n").ID
	rig.MakePrivate(t)
	testserver.SettleServed(t, rig.Served)
	missingDocument := uuid.NewString()
	for _, route := range []struct {
		name, hidden, missing string
		joined                bool
	}{
		{"/api/v1/issues/{key}/events", "/api/v1/issues/" + issue + "/events", "/api/v1/issues/" + apitest.MissingIssue + "/events", false},
		{"/api/v2/issues/{key}/events", "/api/v2/issues/" + issue + "/events", "/api/v2/issues/" + apitest.MissingIssue + "/events", false},
		{"/api/v1/artifacts/{id}/events", "/api/v1/artifacts/" + document + "/events", "/api/v1/artifacts/" + missingDocument + "/events", false},
		{"/api/v2/artifacts/{id}/events", "/api/v2/artifacts/" + document + "/events", "/api/v2/artifacts/" + missingDocument + "/events", false},
		{"/api/v2/events/pages?issue=", "/api/v2/events/pages?issue=" + issue, "/api/v2/events/pages?issue=" + apitest.MissingIssue, true},
	} {
		t.Run(route.name, func(t *testing.T) {
			read := func(path, login string) (string, []string, int) {
				t.Helper()
				sent.Take()
				response := testserver.ListRead(t, rig.Handler, path, apitest.ListReadOptions{Login: login, Counted: true})
				statements, batched := sent.TakeBatched()
				statements = append(statements, batched...)
				reads := 0
				for _, statement := range statements {
					if strings.Contains(statement, "from events") {
						reads++
					}
				}
				body := strings.NewReplacer(issue, "<owner>", apitest.MissingIssue, "<owner>", document, "<owner>", missingDocument, "<owner>").Replace(response.Body.String())
				return strconv.Itoa(response.Code) + " " + body, statements, reads
			}
			for _, login := range []string{"bob", "dave"} {
				hidden, hiddenStatements, hiddenReads := read(route.hidden, login)
				missing, missingStatements, _ := read(route.missing, login)
				if hidden != missing || !slices.Equal(hiddenStatements, missingStatements) || !route.joined && hiddenReads != 0 {
					t.Errorf("%s: the hidden owner answers %s by\n%s\nand the missing one %s by\n%s", login,
						hidden, strings.Join(hiddenStatements, "\n"), missing, strings.Join(missingStatements, "\n"))
				}
			}
			if owner, _, reads := read(route.hidden, apitest.BrokerTestPerson); !strings.HasPrefix(owner, "200") || !strings.Contains(owner, ".created") || reads == 0 {
				t.Errorf("the project's owner gets no event after %d reads of events: %s", reads, owner)
			}
		})
	}
}
