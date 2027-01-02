//go:build testhooks

package sight_test

import (
	"bufio"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func plantWord(t *testing.T, database *store.Store, person, word, project, ask, artifact string) {
	t.Helper()
	id := uuid.NewString()
	apitest.SeedExec(t, database, "a definition of "+word, `
		insert into definitions (id, person, ask_id, artifact_id, project, words)
		values ($1, $2, nullif($3, '')::uuid, nullif($4, '')::uuid, nullif($5, ''), array[$6::text])`,
		id, person, ask, artifact, project, word)
	if err := database.RecordDefineUse(t.Context(), database.Pool, store.DefineUse{
		DefinitionID: id, Person: person, Project: project, Words: []string{word},
	}); err != nil {
		t.Fatalf("record that %s asked about %s: %v", person, word, err)
	}
}

func seedArchitectureSource(t *testing.T, database *store.Store, project string) {
	t.Helper()
	apitest.SeedExec(t, database, project+"'s architecture source", `
		insert into architecture_sources (project_key, repo, branch, installation_id, created_by, last_error)
		values ($1, 'acme/' || lower($1), 'main', 7, $2, $1 || ' has no such branch')`, project, hiddenAgent)
}

const hiddenAgent = `{"kind":"session","id":"` + apitest.SightHiddenSession + `","project":"` + apitest.SightHidden + `","origin":{"session_title":"At work in HIDDEN"}}`

func plantReasoning(t *testing.T, database *store.Store, person, project, issue, of string) {
	t.Helper()
	apitest.SeedExec(t, database, "a lens, its finding, a lens on that finding and a risk of "+project+" under "+issue, `
		with named as (select gen_random_uuid()::text as lens, gen_random_uuid()::text as chained, gen_random_uuid()::text as risk),
		nodes as (
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
			select held.kind, held.id, held.supertag, 'project', 'live', held.attributes, now(), jsonb_build_object('kind', 'user', 'id', $1::text), 0, $2
			from named, lateral (values
				('lens', lens, 'lens', jsonb_build_object('verdict', 'A verdict on ' || $4::text)),
				('block', 'lens/' || lens || '#f1', 'block', '{}'),
				('lens', chained, 'lens', jsonb_build_object('verdict', 'A chained verdict on ' || $4::text)),
				('risk', risk, 'risk', jsonb_build_object('heading', 'A risk heading on ' || $4::text, 'early_warning', '', 'prevention', ''))
			) held (kind, id, supertag, attributes)
		)
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select held.from_kind, held.from_id, held.kind, held.to_kind, held.to_id, now(), jsonb_build_object('kind', 'user', 'id', $1::text), 0
		from named, lateral (values
			('lens', lens, 'has_kind', 'lens_kind', 'trade-off'),
			('lens', lens, 'part_of', 'issue', $3::text),
			('lens', lens, 'authored_by', 'person', $1::text),
			('block', 'lens/' || lens || '#f1', 'part_of', 'lens', lens),
			('block', 'lens/' || lens || '#f1', 'text', 'value', 'A finding on ' || $4::text),
			('block', 'lens/' || lens || '#f1', 'authored_by', 'person', $1::text),
			('lens', chained, 'has_kind', 'lens_kind', 'trade-off'),
			('lens', chained, 'part_of', 'block', 'lens/' || lens || '#f1'),
			('lens', chained, 'authored_by', 'person', $1::text),
			('risk', risk, 'part_of', 'issue', $3::text),
			('risk', risk, 'authored_by', 'person', $1::text)) held (from_kind, from_id, kind, to_kind, to_id)`,
		person, project, issue, of)
}

func plantQuestion(t *testing.T, database *store.Store, person, project, words string) {
	t.Helper()
	id := uuid.NewString()
	apitest.SeedExec(t, database, "a question of the command bar in "+project, `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		values ($1, $2, $1, $3, $4, jsonb_build_object($5::text, $6::text), now(), jsonb_build_object('kind', 'user', 'id', $7::text), 0, $8)`,
		graphstore.KindInteraction, id, graphstore.VisibilityProject, graphstore.StateLive, graphstore.AttributeWords, words, person, project)
	apitest.SeedExec(t, database, "the author of that question", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ($1, $2, $3, $4, $5, now(), jsonb_build_object('kind', 'user', 'id', $5::text), 0)`,
		graphstore.KindInteraction, id, graphstore.TupleAuthoredBy, graphstore.KindPerson, person)
}

// plantDeliveryOfAHiddenAgentsMessage gives the person an agent in SEEN that got a direct message from an agent of HIDDEN.
// That one writes as its person, so the parties of the message don't name it.
func plantDeliveryOfAHiddenAgentsMessage(t *testing.T, database *store.Store, person string) {
	t.Helper()
	agent := "session-of-SEEN-" + uuid.NewString()
	apitest.SeedExec(t, database, "place an agent in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, agent, apitest.SightSeen)
	author := model.Actor{Kind: "user", ID: apitest.SightControl, Act: &model.ActorAct{Session: apitest.SightHiddenSession}}
	message := apitest.SeedConversationMessage(t, database, author, "A note on HIDDEN", graphstore.PartySession(agent))
	apitest.SeedMessageParties(t, database, message, "person:"+apitest.SightControl, graphstore.PartySession(agent))
	apitest.SeedExec(t, database, "its delivery to the person's agent", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('session', $1::text, 'alias_of', 'person', $2::text, now(), '{"kind":"user","id":"alice"}', 0),
		       ('message', $3::text, 'delivered_to', 'session', $1::text, now(), '{"kind":"user","id":"alice"}', 0)`, agent, person, message)
}

type listReader struct {
	name string
	// session is false for a person at the sign-in and for a personal token.
	session bool
	get     func(t *testing.T, target string) *httptest.ResponseRecorder
	send    func(t *testing.T, method, target string, body any) *httptest.ResponseRecorder
}

func signedIn(rig *testserver.BrokerTokenRig, login string) listReader {
	return listReader{name: login + " at the sign-in", get: func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, login)
	}}
}

func agentReading(t *testing.T, rig *testserver.BrokerTokenRig, name, person string, projects ...string) listReader {
	t.Helper()
	agent := testserver.NewPersonsAgent(t, rig, person, projects...)
	send := func(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return rig.Serve(agent.Broker.Presenting(t, method, target, agent.Token, body))
	}
	return listReader{name: name, session: true, send: send, get: func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		return send(t, http.MethodGet, target, nil)
	}}
}

func TestTheseListsGiveAPrivateProjectToItsMembersAlone(t *testing.T) {
	t.Parallel()
	const reachesAPrivateAgent, reachedPerson = "A remark of the open project for an agent.", "reached-through-an-agent"
	var ownRemark string
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true})
	f := routedrives.SightFixtureOn(t, rig, func(f *routedrives.SightFixture) {
		for _, of := range []apitest.ProjectFixture{f.Seen, f.Hidden} {
			seedArchitectureSource(t, rig.Database, of.Key)
			testserver.SeededID(t, rig, "comment", "/api/v1/artifacts/"+of.Document+"/comments", map[string]any{"body": "A remark on " + of.Key + "'s document."})
			apitest.RequireTaken(t, "write "+of.Key+"'s constraint", rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+of.Issue+"/constraints",
				map[string]any{"standard": of.Key + "'s rule", "reference": of.Key + "'s notes"}), http.StatusCreated)
			apitest.RequireTaken(t, "write "+of.Key+"'s second constraint", rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+of.Issue+"/constraints",
				map[string]any{"standard": "An unplaced rule on " + of.Key, "reference": of.Key + "'s notes"}), http.StatusCreated)
			apitest.SeedExec(t, rig.Database, "take the project off its node", `update graph_nodes set project_key = null
				where kind = $1 and attributes->>'standard' = 'An unplaced rule on ' || $2`, graphstore.KindConstraint, of.Key)
			plantReasoning(t, rig.Database, apitest.BrokerTestPerson, apitest.SightSeen, of.Issue, of.Key)
			plantQuestion(t, rig.Database, apitest.BrokerTestPerson, of.Key, "What is "+of.Key+" for?")
		}
		apitest.SeedExec(t, rig.Database, "the reader's own node", `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('person', $1::text, 'person', 'project', 'live', '{}', now(), jsonb_build_object('kind', 'user', 'id', $1::text), 0) on conflict do nothing`, apitest.SightControl)
		apitest.SeedExec(t, rig.Database, "a remark of each project reaches a session of the reader", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			select 'session', $1::text, 'alias_of', 'person', $2::text, now(), jsonb_build_object('kind', 'user', 'id', $2::text), 0
			union all select 'comment', id::text, 'delivered_to', 'session', $1::text, now(), jsonb_build_object('kind', 'user', 'id', $2::text), 0
				from comments where body like any($3)`, "ses-of-the-reader", apitest.SightControl, []string{"A remark on SEEN.%", "A remark on HIDDEN.%"})
		apitest.SeedExec(t, rig.Database, "the record of that session", `insert into session_owners (session_id, login) values ($1, $2)`, "ses-of-the-reader", apitest.SightControl)
		reached := testserver.SeededID(t, rig, "comment", "/api/v1/issues/"+f.Seen.Issue+"/comments", map[string]any{"body": reachesAPrivateAgent})
		apitest.SeedExec(t, rig.Database, "the page of who has an agent at work in HIDDEN alone", `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('person', $1::text, 'person', 'project', 'live', '{}', now(), jsonb_build_object('kind', 'user', 'id', $1::text), 0)`, reachedPerson)
		for _, login := range []string{apitest.SightControl, reachedPerson} {
			agent := "ses-at-work-of-" + login
			apitest.SeedExec(t, rig.Database, "place an agent in HIDDEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, agent, apitest.SightHidden)
			apitest.SeedExec(t, rig.Database, "a remark of SEEN reaches that agent", `
				insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
				values ('session', $1::text, 'alias_of', 'person', $2::text, now(), jsonb_build_object('kind', 'user', 'id', $2::text), 0),
				       ('comment', $3::text, 'delivered_to', 'session', $1::text, now(), jsonb_build_object('kind', 'user', 'id', $2::text), 0)`, agent, login, reached)
		}
		wrote := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+f.Seen.Issue+"/comments",
			map[string]any{"body": "A remark that the reader wrote."}, apitest.SightControl)
		apitest.RequireTaken(t, "the reader's own remark", wrote, http.StatusCreated)
		ownRemark = apitest.DecodeBody[struct{ ID string }](t, wrote).ID
		apitest.SeedExec(t, rig.Database, "it reaches the reader's agent in HIDDEN", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('comment', $1::text, 'delivered_to', 'session', $2::text, now(), jsonb_build_object('kind', 'user', 'id', $3::text), 0)`,
			ownRemark, "ses-at-work-of-"+apitest.SightControl, apitest.SightControl)
		deleted := testserver.SeededID(t, rig, "comment", "/api/v1/issues/"+f.Seen.Issue+"/comments", map[string]any{"body": "A remark to delete."})
		apitest.SeedExec(t, rig.Database, "HIDDEN's agent deletes it", `update comments set body = '', deleted_at = now(), deleted_by = $2 where id = $1`, deleted, hiddenAgent)
		apitest.RequireTaken(t, "name HIDDEN's session in the new-issue settings", apitest.DispatchRequest(t, rig.Handler, http.MethodPut,
			"/api/v2/settings/new-issue", map[string]any{"label": "filed-by-hand", "session": apitest.SightHiddenSession}, apitest.BrokerTestPerson), http.StatusOK)
	})
	members := []listReader{signedIn(rig, apitest.SightControl),
		agentReading(t, rig, "the project's agent", apitest.SightControl, apitest.SightHidden, apitest.SightSeen)}
	others := []listReader{signedIn(rig, apitest.SightOutsider),
		agentReading(t, rig, "an outsider's agent", apitest.SightOutsider),
		agentReading(t, rig, "a member's agent with a token for another project", apitest.SightControl, apitest.SightSeen)}
	written := func(of string) []string {
		return []string{"A remark on " + of + ".", "A remark on " + of + "'s document.", of + "'s rule", "An unplaced rule on " + of, "A verdict on " + of, "A finding on " + of,
			"A chained verdict on " + of, "A risk heading on " + of, "What is " + of + " for?"}
	}
	const unplaced = "An unplaced rule on "
	addressed := func(of string) []string {
		return slices.DeleteFunc(written(of), func(text string) bool { return text == unplaced+of })
	}
	rows := []struct {
		target       string
		seen, hidden []string
	}{
		{"/api/v1/settings/project-default-assignees", []string{apitest.SightSeen}, []string{apitest.SightHidden}},
		{"/api/v1/settings/architecture-sources", []string{"acme/seen", "/projects/SEEN/"}, []string{"acme/hidden", "/projects/HIDDEN/", "At work in HIDDEN"}},
		{"/api/v1/settings/new-issue", []string{"filed-by-hand"}, []string{apitest.SightHiddenSession}},
		{"/api/v2/settings/new-issue", []string{"filed-by-hand"}, []string{apitest.SightHiddenSession}},
		{"/api/v1/people/" + apitest.BrokerTestPerson + "/nodes", written(apitest.SightSeen), append(written(apitest.SightHidden), "At work in HIDDEN")},
		{"/api/v2/nodes?person=" + apitest.BrokerTestPerson, addressed(apitest.SightSeen), append(written(apitest.SightHidden), unplaced+apitest.SightSeen, "At work in HIDDEN")},
		{"/api/v1/people/" + apitest.SightControl + "/nodes", []string{"A remark on SEEN.", graphstore.TupleDeliveredTo}, []string{"A remark on HIDDEN.", reachesAPrivateAgent}},
		{"/api/v2/nodes?person=" + apitest.SightControl, []string{"A remark on SEEN.", graphstore.TupleDeliveredTo}, []string{"A remark on HIDDEN.", reachesAPrivateAgent}},
		{"/api/v2/nodes?project=" + apitest.SightSeen + "&person=" + apitest.BrokerTestPerson, []string{"A remark on SEEN."}, nil},
		{"/api/v1/people", []string{apitest.SightControl}, nil},
		{"/api/v1/users", []string{apitest.SightControl}, nil},
		{"/api/v2/users", []string{apitest.SightControl}, nil},
	}
	personPages := []string{"/api/v1/people/%s/nodes", "/api/v2/nodes?person=%s"}
	require := func(when string, reader listReader, target string, want, without []string) {
		t.Helper()
		response := reader.get(t, target)
		answer := fmt.Sprintf("%v\n%s", response.Header(), response.Body.String())
		if response.Code != http.StatusOK {
			t.Errorf("%s, %s as %s: %d %s", when, target, reader.name, response.Code, answer)
			return
		}
		for _, text := range want {
			if !strings.Contains(answer, text) {
				t.Errorf("%s, %s as %s lacks %q: %s", when, target, reader.name, text, answer)
			}
		}
		for _, text := range without {
			if strings.Contains(strings.ToUpper(answer), strings.ToUpper(text)) {
				t.Errorf("%s, %s as %s names %q: %s", when, target, reader.name, text, answer)
			}
		}
	}
	for _, version := range []string{"/api/v1/people/" + apitest.BrokerTestPerson + "/nodes", "/api/v2/nodes?person=" + apitest.BrokerTestPerson} {
		for login, sees := range map[string]bool{apitest.SightControl: true, apitest.SightOutsider: false} {
			request := apitest.NewDispatchRequest(t, http.MethodGet, version, nil, login)
			request.Header.Set("Dispatch-Trees", "1")
			response := rig.Serve(request)
			answer := response.Body.String()
			if response.Code != http.StatusOK || !strings.Contains(answer, `"title_tree"`) || !strings.Contains(answer, "A remark on SEEN.") || strings.Contains(answer, apitest.SightHidden) != sees {
				t.Errorf("%s with trees as %s: %d %s, want 200 with the trees of SEEN's titles, and HIDDEN's: %t", version, login, response.Code, answer, sees)
			}
		}
	}
	for _, reader := range others {
		of := func(project string) string {
			response := reader.get(t, "/api/v2/nodes?project="+project+"&person="+apitest.BrokerTestPerson)
			return strings.ReplaceAll(fmt.Sprintf("%d %s", response.Code, response.Body.String()), project, "THE-KEY")
		}
		if hidden, missing := of(apitest.SightHidden), of("NOSUCH"); hidden != missing {
			t.Errorf("the nodes of HIDDEN as %s: %s, want what a project that doesn't exist answers: %s", reader.name, hidden, missing)
		}
		for _, page := range personPages {
			of := func(login string) string {
				response := reader.get(t, fmt.Sprintf(page, login))
				return strings.ReplaceAll(fmt.Sprintf("%d %s", response.Code, response.Body.String()), login, "THE-LOGIN")
			}
			if reached, nobody := of(reachedPerson), of("nobody-at-all"); reached != nobody {
				t.Errorf("%s of who was reached through a hidden agent alone, as %s: %s, want what a login that nobody holds answers: %s", page, reader.name, reached, nobody)
			}
		}
	}
	type node struct {
		ID        string
		Relations []string
	}
	for _, page := range personPages {
		for _, reader := range members {
			require("while HIDDEN is private", reader, fmt.Sprintf(page, reachedPerson), []string{reachesAPrivateAgent, graphstore.TupleDeliveredTo}, nil)
		}
		for _, reader := range slices.Concat(members, others) {
			want := []string{graphstore.TupleAuthoredBy}
			if slices.ContainsFunc(members, func(member listReader) bool { return member.name == reader.name }) {
				want = append(want, graphstore.TupleDeliveredTo)
			}
			response := reader.get(t, fmt.Sprintf(page, apitest.SightControl))
			answer := apitest.DecodeBody[struct {
				Total       int
				Rows, Items []node
			}](t, response)
			nodes := append(answer.Rows, answer.Items...)
			at := slices.IndexFunc(nodes, func(row node) bool { return row.ID == ownRemark })
			if at < 0 || !slices.Equal(nodes[at].Relations, want) || answer.Total != len(nodes) {
				t.Errorf("%s of %s as %s: %s, want the remark %s with %q, and the number of its rows as the total",
					page, apitest.SightControl, reader.name, response.Body, ownRemark, want)
			}
		}
	}
	for _, row := range rows {
		for _, reader := range members {
			require("while HIDDEN is private", reader, row.target, slices.Concat(row.seen, row.hidden), nil)
		}
		for _, reader := range others {
			require("while HIDDEN is private", reader, row.target, row.seen, append([]string{apitest.SightHidden}, row.hidden...))
		}
	}
	f.HiddenNoLonger(t)
	for _, row := range rows {
		for _, reader := range others {
			require("while every project is public", reader, row.target, slices.Concat(row.seen, row.hidden), nil)
		}
	}
}

func TestAQuestionAskedOutsideAnyProjectIsHeldToWhoAskedIt(t *testing.T) {
	t.Parallel()
	const person = apitest.BrokerTestPerson
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true})
	f := routedrives.SightFixtureOn(t, rig, nil)
	personal := func(name string, projects ...string) string {
		minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": name, "projects": projects}, person)
		apitest.RequireTaken(t, "mint "+name, minted, http.StatusCreated)
		return apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	}
	unlisted, listed := personal("lists-nothing"), personal("lists-seen", apitest.SightSeen)
	session, otherSession := agentReading(t, rig, "the session that asked", person, apitest.SightSeen), agentReading(t, rig, "another session", person, apitest.SightSeen)
	unlistedSession := agentReading(t, rig, "a session whose token lists nothing", person)
	ask := func(what string, response *httptest.ResponseRecorder) string {
		t.Helper()
		apitest.RequireTaken(t, what, response, http.StatusCreated)
		return apitest.DecodeBody[apitest.AskedRun](t, response).ID
	}
	question := func(words, project string) map[string]any { return map[string]any{"words": words, "project": project} }
	const asks = "/api/v2/going-requests"
	bySignIn := ask("ask at the sign-in", apitest.DispatchRequest(t, rig.Handler, http.MethodPost, asks, question("Asked at the sign-in?", ""), person))
	byToken := ask("ask with a personal token", apitest.AgentRequest(t, rig.Handler, http.MethodPost, asks, question("Asked with a token?", ""), unlisted))
	bySession := ask("ask as a session", session.send(t, http.MethodPost, asks, question("Asked by a session?", "")))
	ofSeen := ask("ask about SEEN with a personal token", apitest.AgentRequest(t, rig.Handler, http.MethodPost, asks, question("Asked about SEEN?", apitest.SightSeen), unlisted))
	run := uuid.NewString()
	apitest.SeedExec(t, rig.Database, "a run of the command bar outside any project", `
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('interaction', $1, 'interaction', 'author', 'live', jsonb_build_object('source', $2::text, 'words', 'Asked in a run?'), now(),
			jsonb_build_object('kind', 'user', 'id', $3::text, 'proven', true), 0)`, run, graphstore.InteractionSourceAgentRun, person)
	apitest.SeedExec(t, rig.Database, "its author", `
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		values ('interaction', $1, 'authored_by', 'person', $2, now(), jsonb_build_object('kind', 'user', 'id', $2::text), 0)`, run, person)
	const kept = "A verdict that alice kept to herself"
	apitest.SeedExec(t, rig.Database, "a lens on an issue that its author alone reads", `
		with lens as (
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
			values ('lens', gen_random_uuid()::text, 'lens', 'author', 'live', jsonb_build_object('verdict', $1::text), now(),
				jsonb_build_object('kind', 'user', 'id', $2::text, 'proven', true), 0, $3) returning id)
		insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
		select 'lens', lens.id, tie.kind, tie.to_kind, tie.to_id, now(), jsonb_build_object('kind', 'user', 'id', $2::text), 0
		from lens, lateral (values ('has_kind', 'lens_kind', 'trade-off'), ('part_of', 'issue', $4::text), ('authored_by', 'person', $2::text)) tie (kind, to_kind, to_id)`,
		kept, person, apitest.SightSeen, f.Seen.Issue)
	withToken := func(name, token string) listReader {
		return listReader{name: name, get: func(t *testing.T, target string) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.AgentRequest(t, rig.Handler, http.MethodGet, target, nil, token)
		}}
	}
	signedIn := listReader{name: "the person at the sign-in", get: func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, person)
	}}
	asked := []string{bySignIn, byToken, bySession, ofSeen}
	named := url.Values{}
	for _, id := range asked {
		named.Add("ref", "dispatch://"+graphstore.KindInteraction+"/"+id)
	}
	for _, reader := range []struct {
		listReader
		lists, opens []string
	}{
		{signedIn, []string{bySignIn, run}, []string{bySignIn}},
		{withToken("a personal token that lists nothing", unlisted), []string{ofSeen}, []string{ofSeen}},
		{withToken("a personal token for another project", listed), []string{ofSeen}, []string{ofSeen}},
		{session, nil, []string{bySession}},
		{otherSession, nil, nil},
		{unlistedSession, nil, nil},
	} {
		for _, target := range []string{"/api/v1/people/" + person + "/nodes?limit=200", "/api/v2/nodes?limit=200&person=" + person} {
			answer := reader.get(t, target)
			if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), "A remark on SEEN.") {
				t.Errorf("%s as %s: %d %s, want 200 with a public remark", target, reader.name, answer.Code, answer.Body.String())
			}
			if reader.session && !strings.Contains(answer.Body.String(), kept) {
				t.Errorf("%s as %s lacks the lens that its person kept on an issue: %s", target, reader.name, answer.Body.String())
			}
			for _, id := range append([]string{run}, asked...) {
				if holds := strings.Contains(answer.Body.String(), id); holds != slices.Contains(reader.lists, id) {
					t.Errorf("%s as %s holds the question %s: %t, want %t", target, reader.name, id, holds, !holds)
				}
			}
		}
		answer := reader.get(t, "/api/v2/reference-targets?"+named.Encode())
		if answer.Code != http.StatusOK {
			t.Fatalf("the questions by their addresses as %s: %d %s", reader.name, answer.Code, answer.Body.String())
		}
		for at, target := range apitest.DecodeBody[core.PageForTest[displaymodel.ReferenceTarget]](t, answer).Items {
			if opens := slices.Contains(reader.opens, asked[at]); target.Gone == opens {
				t.Errorf("the question %s by its address as %s: gone %t, want %t", asked[at], reader.name, target.Gone, !opens)
			}
		}
	}
}

func TestASpecSourceHidesItsWriterFromACallerWhoDoesNotSeeThatAgentsProject(t *testing.T) {
	t.Parallel()
	options := testserver.ArchitectureAppOptions(t, apitest.SpecSourceFake("acme/seen"))
	options.TestHooks = true
	rig := testserver.NewBrokerTokenRigOn(t, options)
	f := routedrives.SightFixtureOn(t, rig, func(*routedrives.SightFixture) {
		apitest.SeedExec(t, rig.Database, "SEEN's spec source, which HIDDEN's agent named", `
			insert into spec_sources (project_key, repo, branch, enabled, created_by) values ($1, 'acme/seen', 'main', true, $2)`,
			apitest.SightSeen, hiddenAgent)
	})
	require := func(when, login string, named bool) {
		t.Helper()
		for _, version := range []string{"/api/v1", "/api/v2"} {
			sources := version + "/projects/" + apitest.SightSeen + "/spec-sources"
			for _, send := range []struct {
				what, method, target string
				body                 any
			}{
				{"the list", http.MethodGet, sources, nil},
				{"a save that changes nothing", http.MethodPut, sources + "/acme/seen", map[string]string{"branch": "main"}},
				{"a save of another branch", http.MethodPut, sources + "/acme/seen", map[string]string{"branch": "release"}},
				{"a save of the first branch again", http.MethodPut, sources + "/acme/seen", map[string]string{"branch": "main"}},
			} {
				response := apitest.DispatchRequest(t, rig.Handler, send.method, send.target, send.body, login)
				answer := response.Body.String()
				if response.Code != http.StatusOK || !strings.Contains(answer, "acme/seen") {
					t.Fatalf("%s, %s at %s as %s: %d %s", when, send.what, version, login, response.Code, answer)
				}
				for _, text := range []string{apitest.SightHiddenSession, "At work in HIDDEN"} {
					if strings.Contains(answer, text) != named {
						t.Errorf("%s, %s at %s as %s names %q: %t, want %t: %s", when, send.what, version, login, text, !named, named, answer)
					}
				}
			}
		}
	}
	require("while HIDDEN is private", apitest.SightControl, true)
	require("while HIDDEN is private", apitest.SightOutsider, false)
	var written, real int
	if err := rig.Database.Pool.QueryRow(t.Context(), `
		select count(*), count(*) filter (where payload->'source'->'created_by'->>'id' = $1)
		from events where type = 'settings.spec_source.updated'`, apitest.SightHiddenSession).Scan(&written, &real); err != nil {
		t.Fatal(err)
	}
	if written == 0 || real != written {
		t.Errorf("%d of the %d events of the source name the agent that named it, want each", real, written)
	}
	f.HiddenNoLonger(t)
	require("while every project is public", apitest.SightOutsider, true)
}

func TestAnAgentReadsNoWordThatWasAskedAboutInAHiddenProject(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true})
	f := routedrives.SightFixtureOn(t, rig, func(f *routedrives.SightFixture) {
		plantWord(t, rig.Database, apitest.SightControl, "seen-in-a-document", "", "", f.Seen.Document)
		plantWord(t, rig.Database, apitest.SightControl, "seen-in-a-question", apitest.SightSeen, f.Seen.Ask, "")
		plantWord(t, rig.Database, apitest.SightControl, "document-with-its-project", apitest.SightHidden, "", f.Hidden.Document)
		plantWord(t, rig.Database, apitest.SightControl, "document-without-its-project", "", "", f.Hidden.Document)
		plantWord(t, rig.Database, apitest.SightControl, "question-without-its-project", "", f.Hidden.Ask, "")
		if err := rig.Database.RecordDefineUse(t.Context(), rig.Database.Pool, store.DefineUse{
			DefinitionID: "gone", Person: apitest.SightControl, Words: []string{"without-a-definition"},
		}); err != nil {
			t.Fatal(err)
		}
	})
	seen := []string{"seen-in-a-document", "seen-in-a-question"}
	ofBoth := append([]string{"document-with-its-project", "document-without-its-project", "question-without-its-project"}, seen...)
	every := append([]string{"without-a-definition"}, ofBoth...)
	others := []listReader{agentReading(t, rig, "an outsider's agent", apitest.SightOutsider, apitest.SightSeen),
		agentReading(t, rig, "the reader's own agent with a token for another project", apitest.SightControl, apitest.SightSeen)}
	members := []listReader{signedIn(rig, apitest.SightControl),
		agentReading(t, rig, "the reader's own agent with a token for both projects", apitest.SightControl, apitest.SightHidden, apitest.SightSeen)}
	require := func(when string, readers []listReader, want []string) {
		t.Helper()
		target := "/api/v2/words?reader=" + url.QueryEscape(apitest.SightControl)
		for _, page := range []struct {
			query string
			want  []string
		}{{"", want}, {"&offset=50", nil}} {
			for _, reader := range readers {
				response := reader.get(t, target+page.query)
				if response.Code != http.StatusOK {
					t.Fatalf("%s, %s%s as %s: %d %s", when, target, page.query, reader.name, response.Code, response.Body.String())
				}
				answer := apitest.DecodeBody[core.PageForTest[store.ReaderWord]](t, response)
				var words []string
				for _, item := range answer.Items {
					words = append(words, item.Word)
				}
				slices.Sort(words)
				if !slices.Equal(words, slices.Sorted(slices.Values(page.want))) || answer.Total != len(want) {
					t.Errorf("%s, %s%s answers %s %q of %d, want %q of %d", when, target, page.query, reader.name, words, answer.Total, page.want, len(want))
				}
			}
		}
	}
	require("while HIDDEN is private", others, seen)
	require("while HIDDEN is private", members, ofBoth)
	refused := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/words?reader="+url.QueryEscape(apitest.SightControl), nil, apitest.SightOutsider)
	if refused.Code != http.StatusForbidden || !strings.Contains(refused.Body.String(), "READER_WORDS_FORBIDDEN") || strings.Contains(refused.Body.String(), "in-a-document") {
		t.Errorf("%s asks for another person's words: %d %s, want 403 READER_WORDS_FORBIDDEN", apitest.SightOutsider, refused.Code, refused.Body.String())
	}
	f.HiddenNoLonger(t)
	require("while every project is public", slices.Concat(others, members), every)
}

func TestTheseListsReadAsBeforeWhileNoProjectIsPrivate(t *testing.T) {
	t.Parallel()
	trace := &apitest.ListReadStatements{}
	f := routedrives.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, Tracer: trace}), func(f *routedrives.SightFixture) {
		apitest.SeedExec(t, f.Rig.Database, "a session of the person whose page is read", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('session', 'ses-of-the-person', 'alias_of', 'person', $1::text, now(), jsonb_build_object('kind', 'user', 'id', $1::text), 0)`, apitest.BrokerTestPerson)
	})
	statements := func(target, condition string) (judged, all int) {
		t.Helper()
		for range 2 {
			trace.Take()
			request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, apitest.SightOutsider)
			response := httptest.NewRecorder()
			f.Rig.Handler.ServeHTTP(response, request.WithContext(context.WithValue(t.Context(), apitest.CountedRead{}, true)))
			if response.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", target, response.Code, response.Body.String())
			}
		}
		for _, sent := range trace.Take() {
			all++
			if strings.Contains(sent.Sql, condition) {
				judged++
			}
		}
		return judged, all
	}
	// A person's nodes are always held to the project of a check's result, so only the rule for a node tells their hiding
	// form. Whether the page is shown is a statement of its own, and so are the names of the nodes of a list. While a project is private, two more statements find the
	// person's sessions that the reader sees.
	const ofAProject, ofANode = "->'sees'", access.Marker + "StoreNodeClause"
	lists := []struct {
		target, condition string
		judged, hiding    int
	}{
		{"/api/v1/settings/project-default-assignees", ofAProject, 1, 0},
		{"/api/v1/settings/architecture-sources", ofAProject, 1, 0},
		{"/api/v2/words?reader=" + url.QueryEscape(apitest.SightOutsider), ofAProject, 1, 0},
		{"/api/v1/people/" + apitest.BrokerTestPerson + "/nodes", ofANode, 2, 2},
		{"/api/v2/nodes?person=" + apitest.BrokerTestPerson, ofANode, 3, 2},
	}
	private := map[string]int{}
	for _, list := range lists {
		judged, all := statements(list.target, list.condition)
		if judged != list.judged {
			t.Errorf("%s judges %d statements while a project is private, want %d", list.target, judged, list.judged)
		}
		private[list.target] = all - list.hiding
	}
	f.HiddenNoLonger(t)
	for _, list := range lists {
		if judged, all := statements(list.target, list.condition); judged != 0 || all != private[list.target] {
			t.Errorf("%s sends %d statements and judges %d while every project is public, want %d and none", list.target, all, judged, private[list.target])
		}
	}
}

func TestAPersonWhoWroteOnlyInAHiddenProjectAnswersAsNobody(t *testing.T) {
	t.Parallel()
	const (
		remarks, reasons = "remarks-on-hidden@example.com", "reasons-in-hidden@example.com"
		unplaced, asks   = "reasons-that-name-no-project@example.com", "asks-in-hidden@example.com"
		hears            = "hears-from-hidden@example.com"
		idle, nobody     = "idle@example.com", "nobody-at-all@example.com"
		remark           = "A remark on HIDDEN by one who writes nowhere else."
	)
	writers := []string{remarks, reasons, unplaced, asks}
	hidden := append([]string{hears}, writers...)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true})
	f := routedrives.SightFixtureOn(t, rig, func(f *routedrives.SightFixture) {
		apitest.RequireTaken(t, "a remark on HIDDEN", apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
			"/api/v1/issues/"+f.Hidden.Issue+"/comments", map[string]any{"body": remark}, remarks), http.StatusCreated)
		apitest.SeedExec(t, rig.Database, "a person who never wrote", `insert into people (email) values ($1) on conflict do nothing`, idle)
		plantReasoning(t, rig.Database, reasons, apitest.SightHidden, f.Hidden.Issue, apitest.SightHidden)
		plantReasoning(t, rig.Database, unplaced, apitest.SightHidden, f.Hidden.Issue, apitest.SightHidden)
		plantQuestion(t, rig.Database, asks, apitest.SightHidden, "What is HIDDEN for?")
		plantDeliveryOfAHiddenAgentsMessage(t, rig.Database, hears)
		apitest.SeedExec(t, rig.Database, "nodes that name no project", `update graph_nodes set project_key = null where made_by->>'id' = $1`, unplaced)
		apitest.SeedExec(t, rig.Database, "the writers' own nodes", `
			insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			select 'person', login, 'person', 'project', 'live', '{}', now(), jsonb_build_object('kind', 'user', 'id', login), 0
			from unnest($1::text[]) login on conflict do nothing`, hidden)
	})
	outsider := signedIn(rig, apitest.SightOutsider)
	others := []listReader{outsider, agentReading(t, rig, "an outsider's agent", apitest.SightOutsider),
		agentReading(t, rig, "a member's agent with a token for another project", apitest.SightControl, apitest.SightSeen)}
	page := func(reader listReader, person, query string) (v1, v2 string) {
		t.Helper()
		said := func(target string) string {
			answer := reader.get(t, target)
			return strings.ReplaceAll(fmt.Sprintf("%d %s", answer.Code, answer.Body.String()), person, "THE-LOGIN")
		}
		return said("/api/v1/people/" + person + "/nodes?" + query), said("/api/v2/nodes?person=" + person + "&" + query)
	}
	for _, query := range []string{"limit=20", "limit=20&offset=50"} {
		for _, reader := range others {
			wantV1, wantV2 := page(reader, nobody, query)
			if !strings.HasPrefix(wantV1, "404 ") || !strings.HasPrefix(wantV2, "200 ") {
				t.Fatalf("the nodes of nobody as %s: %s and %s, want 404 and 200", reader.name, wantV1, wantV2)
			}
			for _, person := range append([]string{idle}, hidden...) {
				if v1, v2 := page(reader, person, query); v1 != wantV1 || v2 != wantV2 {
					t.Errorf("the nodes of %s (%s) as %s: %s and %s, want what nobody's answer: %s and %s", person, query, reader.name, v1, v2, wantV1, wantV2)
				}
			}
		}
	}
	member := signedIn(rig, apitest.SightControl)
	for _, person := range writers {
		if v1, v2 := page(member, person, "limit=20"); !strings.HasPrefix(v1, "200 ") || !strings.Contains(v1, "HIDDEN") || !strings.Contains(v2, "HIDDEN") {
			t.Errorf("the nodes of %s as a member: %s and %s, want what they wrote", person, v1, v2)
		}
		if v1, _ := page(member, person, "limit=20&offset=50"); !strings.HasPrefix(v1, "200 ") {
			t.Errorf("a page behind the last node of %s as a member: %s, want 200", person, v1)
		}
	}
	if v1, _ := page(member, hears, "limit=20"); !strings.HasPrefix(v1, "200 ") {
		t.Errorf("the nodes of %s, whose agent got a message that the member may read, as a member: %s, want 200", hears, v1)
	}
	token := testserver.PersonalTokenOwnedBy(t, rig.Database, remarks, model.ScopePerson)
	for _, reader := range []listReader{
		signedIn(rig, remarks),
		agentReading(t, rig, "the writer's agent", remarks, apitest.SightSeen),
		{name: "the writer's personal token", get: func(t *testing.T, target string) *httptest.ResponseRecorder {
			t.Helper()
			request := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, "")
			request.Header.Set("Authorization", "Bearer "+token)
			return rig.Serve(request)
		}},
	} {
		if v1, v2 := page(reader, remarks, "limit=20"); !strings.HasPrefix(v1, "200 ") || !strings.HasPrefix(v2, "200 ") || strings.Contains(v1+v2, "HIDDEN") {
			t.Errorf("the page of the writer, who isn't in HIDDEN, as %s: %s and %s, want 200 without the remark", reader.name, v1, v2)
		}
	}
	f.HiddenNoLonger(t)
	if v1, v2 := page(outsider, remarks, "limit=20"); !strings.HasPrefix(v1, "200 ") || !strings.Contains(v1, remark) || !strings.Contains(v2, remark) {
		t.Errorf("the writer's nodes as an outsider while every project is public: %s and %s, want the remark", v1, v2)
	}
}

func makePrivate(t *testing.T, database *store.Store, deps core.Deps, project string) {
	t.Helper()
	apitest.AccessWrite(t, database, "make "+project+" private", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, project, by.ID, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, project, model.ProjectPrivate, by)
		return err
	})
}

func TestAReadOfDefinitionsDoesNotMixOldAccessWithNewRows(t *testing.T) {
	t.Parallel()
	const project = "WORDS"
	id := uuid.NewString()
	for _, read := range []struct {
		path   string
		status int
		holds  string
	}{
		{"/api/v2/definitions", http.StatusOK, `{"items":[],"total":0}`},
		{"/api/v2/definitions?limit=0", http.StatusOK, `{"items":[],"total":0}`},
		{"/api/v2/me/definitions", http.StatusOK, `"total":0`},
		{"/api/v2/definitions/" + id, http.StatusNotFound, `"DEFINITION_NOT_FOUND"`},
	} {
		t.Run(read.path, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			commits := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")
			reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits)})
			writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
			apitest.CreateTestProject(t, writer, project)
			document := apitest.UploadDocument(t, writer, "/api/v1/projects/"+project, "brief.md", "# Brief\n\nThe handbook holds the rules.\n").Artifact.ID
			commits.Arm(func() {
				apitest.SeedExec(t, database, "bob's definition", `
					insert into definitions (id, person, artifact_id, project, words) values ($1, 'bob', $2, $3, array['handbook'])`,
					id, document, project)
				makePrivate(t, database, deps, project)
			})
			response := apitest.DispatchRequest(t, reader, http.MethodGet, read.path, nil, "bob")
			if !commits.Fired() {
				t.Fatal("the project did not become private while the request read its access")
			}
			if body := response.Body.String(); response.Code != read.status || !strings.Contains(body, read.holds) || strings.Contains(body, "handbook") {
				t.Errorf("GET %s as the definition's person, who no longer sees its project: %d %s, want %d with %s", read.path, response.Code, body, read.status, read.holds)
			}
		})
	}
}

func TestAStreamOfADefinitionDoesNotMixOldAccessWithANewDraft(t *testing.T) {
	t.Parallel()
	const project = "WORDS"
	for _, suffix := range []string{"", "/stream"} {
		t.Run("/api/v2/definitions/{id}"+suffix, func(t *testing.T) {
			t.Parallel()
			id := uuid.NewString()
			database := storetest.Open(t)
			commits := storetest.NewCommitBetweenReads(access.Marker + "VisibleProjectsSQL")
			reader, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, commits)})
			writer, _, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Store: database})
			apitest.CreateTestProject(t, writer, project)
			document := apitest.UploadDocument(t, writer, "/api/v1/projects/"+project, "brief.md", "# Brief\n\nThe handbook holds the rules.\n").Artifact.ID
			apitest.SeedExec(t, database, "bob's running definition", `
				insert into definitions (id, person, artifact_id, project, words, attempts, started_at, heartbeat_at, draft)
				values ($1, 'bob', $2, $3, array['handbook'], 1, now(), now() + interval '1 hour', '{"definitions": ["before"]}')`,
				id, document, project)
			server := httptest.NewServer(reader)
			defer server.Close()
			ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
			defer cancel()
			request, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+"/api/v2/definitions/"+id+suffix, nil)
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("X-Dispatch-User", "bob")
			request.Header.Set("Accept", "text/event-stream")
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			sent, armed := "", false
			lines := bufio.NewScanner(response.Body)
			for lines.Scan() {
				sent += lines.Text() + "\n"
				if armed || !strings.Contains(sent, "before") {
					continue
				}
				armed = true
				commits.Arm(func() {
					makePrivate(t, database, deps, project)
					apitest.SeedExec(t, database, "a draft written once the project is private",
						`update definitions set draft = '{"definitions": ["afterwards"]}' where id = $1`, id)
				})
			}
			if err := lines.Err(); err != nil || !commits.Fired() {
				t.Fatalf("the stream did not end once the project became private between its reads: %v, %d %q", err, response.StatusCode, sent)
			}
			if strings.Contains(sent, "afterwards") {
				t.Errorf("the stream sent its reader a draft that was written after they lost the project: %q", sent)
			}
		})
	}
}
