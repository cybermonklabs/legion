//go:build testhooks

package inbox_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveInbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestUnreadRepliesAreReadFromThePersonsMarkOn(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{false, true} {
		t.Run(fmt.Sprintf("with a private project %t", private), func(t *testing.T) {
			t.Parallel()
			recorder := &storetest.StatementArgsRecorder{}
			served := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Tracer: recorder})
			rig := seenRig{handler: served.Handler, database: served.Database, deps: served.Deps, agentOf: served.AgentOf}
			apitest.CreateTestProject(t, rig.handler, countsPublicProject, countsPrivateProject)
			readers := map[string]func(method, path string, body any) *httptest.ResponseRecorder{
				"the person": func(method, path string, body any) *httptest.ResponseRecorder { return rig.send(t, method, path, body) },
			}
			if private {
				rig.makePrivate(t)
				readers["their agent"] = rig.agentOf(t, seenReader, countsPublicProject)
			}
			seedConversationsWithAgents(t, rig)
			const few, many = 250, 2_500
			growAnsweredConversations(t, rig, 1, few)
			rows := map[string]float64{}
			for who, send := range readers {
				for path, read := range agentStateRoutes {
					rows[who+path] = rowsOfAgentStates(t, rig, recorder, who, path, read, send)
				}
			}
			growAnsweredConversations(t, rig, few+1, many)
			for who, send := range readers {
				for path, read := range agentStateRoutes {
					if got, want := rowsOfAgentStates(t, rig, recorder, who, path, read, send), rows[who+path]; got != want {
						t.Errorf("%s reads %.0f posts for %s with %d old conversations with an agent, and %.0f with %d", who, want, path, few, got, many)
					}
				}
			}
		})
	}
}

func TestTheStateOfAnAgentLooksOnceForEachConversationOfThePerson(t *testing.T) {
	t.Parallel()
	const conversations, replies = 3, 400
	recorder := &storetest.StatementArgsRecorder{}
	served := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Tracer: recorder})
	rig := seenRig{handler: served.Handler, database: served.Database, deps: served.Deps, agentOf: served.AgentOf}
	seed := fmt.Sprintf(` from unnest(array['marked', 'plain']) agent, generate_series(1, %d) n`, conversations)
	storetest.SeedWithoutTriggers(t, rig.database,
		`insert into comments (id, direct_session_id, author, body, created_at)
			select md5(agent || n)::uuid, agent, '{"kind":"user","id":"`+seenReader+`"}', 'Ready?', '2026-02-01'`+seed,
		`insert into comments (direct_session_id, author, body, created_at, reply_to)
			select agent, jsonb_build_object('kind', 'session', 'id', agent), 'Yes.', '2026-02-02', md5(agent || n)::uuid`+seed+fmt.Sprintf(`, generate_series(1, %d)`, replies),
		`insert into comments (id, direct_session_id, author, body, created_at)
			select md5('other' || n)::uuid, 'marked', '{"kind":"user","id":"carol@example.com"}', 'Ready?', '2026-02-01' from generate_series(1, 200) n`,
		`insert into comments (direct_session_id, author, body, created_at, reply_to)
			select 'marked', '{"kind":"session","id":"marked"}', 'Yes.', '2026-02-02', md5('other' || n)::uuid from generate_series(1, 200) n`,
		`insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
			select '`+seenReader+`', md5(agent || n)::uuid, 'comment', agent, '2026-02-01', case n when 1 then timestamptz '2026-02-03' end`+seed,
		`insert into user_agents (login, session_id, read_through) values ('`+seenReader+`', 'marked', '2026-01-01')`)
	for path, read := range agentStateRoutes {
		before := len(recorder.Matching("user_agent_reply_read"))
		got := read(t, apitest.WantStatus(t, "GET "+path, rig.send(t, http.MethodGet, path, nil), http.StatusOK))
		if unread := (conversations - 1) * replies; got["marked"] != unread || got["plain"] != unread {
			t.Errorf("%s counts the unread replies %v, want %d of each agent", path, got, unread)
		}
		looks, text := 0.0, ""
		for _, statement := range recorder.Matching("user_agent_reply_read")[before:] {
			plan, raw := apitest.AnalyzePlan(t, rig.database, statement.SQL, statement.Args...)
			for _, node := range plan.EveryNode() {
				if node.RelationName == "user_threads" && strings.HasPrefix(node.Alias, "held") {
					looks += node.Loops
				}
			}
			text += raw
		}
		if looks != 2*conversations {
			t.Errorf("%s looks %.0f times for the person's rows of %d conversations with %d replies each, want once for each, and never for those of another person: %s", path, looks, 2*conversations, replies, text)
		}
	}
}

func TestTheStateOfAllAgentsAsksForTheWritersOfFirstPostsAtOnce(t *testing.T) {
	t.Parallel()
	const pinned = 20
	recorder := &storetest.StatementArgsRecorder{}
	served := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Tracer: recorder})
	rig := seenRig{handler: served.Handler, database: served.Database, deps: served.Deps, agentOf: served.AgentOf}
	apitest.CreateTestProject(t, rig.handler, countsPublicProject, countsPrivateProject)
	each := fmt.Sprintf(` from generate_series(1, %d) n`, pinned)
	storetest.SeedWithoutTriggers(t, rig.database,
		`insert into session_projects (session_id, project_key) select kind || n, '`+countsPublicProject+`'`+each+`, unnest(array['pinned ', 'writer ']) kind`,
		`insert into session_owners (session_id, login) select session_id, 'alice' from session_projects`,
		`insert into session_projects_filled default values on conflict do nothing`,
		`insert into comments (id, direct_session_id, author, body)
			select md5('begun ' || n)::uuid, 'pinned ' || n, jsonb_build_object('kind', 'user', 'id', '`+seenReader+`', 'act', jsonb_build_object('session', 'writer ' || n)), 'Ready?'`+each,
		`insert into comments (direct_session_id, author, body, reply_to)
			select 'pinned ' || n, jsonb_build_object('kind', 'session', 'id', 'pinned ' || n), 'Yes.', md5('begun ' || n)::uuid`+each,
		`insert into user_agents (login, session_id, pinned_at) select '`+seenReader+`', 'pinned ' || n, now()`+each)
	rig.makePrivate(t)
	const path = "/api/v1/me/agents/state"
	before := len(recorder.Matching("user_agent_reply_read"))
	counts := agentStateRoutes[path](t, apitest.WantStatus(t, "GET "+path, rig.send(t, http.MethodGet, path, nil), http.StatusOK))
	unread := 0
	for _, count := range counts {
		unread += count
	}
	if len(counts) != pinned || unread != pinned {
		t.Errorf("the state of %d pinned agents with an unread reply each holds %v", pinned, counts)
	}
	statements := recorder.Matching("user_agent_reply_read")[before:]
	if len(statements) == 0 {
		t.Fatal("no statement of the agents' state holds user_agent_reply_read")
	}
	for _, statement := range statements {
		judgedAlone := func(sql string) (writers float64, raw string) {
			plan, raw := apitest.AnalyzePlan(t, rig.database, sql, statement.Args...)
			for _, node := range plan.EveryNode() {
				if strings.HasPrefix(node.Alias, "party") {
					writers += node.Loops
				}
			}
			return writers, raw
		}
		if alone, raw := judgedAlone(statement.SQL); alone > 0 {
			t.Errorf("the access rule judges %.0f writers one by one, want all asked at once: %s", alone, raw)
		}
		if alone, raw := judgedAlone(strings.Replace(statement.SQL, "where asked.id is not null", "where false", 1)); alone == 0 {
			t.Errorf("no writer counts as judged alone where the statement asks about none at once: %s", raw)
		}
	}
}

// TestTheMarksOfMessagesAndAgentsAreThoseThatTheAccessRulePasses: both reads ask once who sees all their agents, and answer what
// access.ConversationClause and access.PostClause pass one by one. Only an agent that began a conversation with an agent with a
// mark is judged by itself. The conversations are with each agent, begun in the person's name by the person, by each agent and by
// two that nobody wrote to, and answered by each agent. Each of them began two, and the person dismissed one of the two. An agent
// began others under its own name, with each agent acting for it.
func TestTheMarksOfMessagesAndAgentsAreThoseThatTheAccessRulePasses(t *testing.T) {
	t.Parallel()
	recorder := &storetest.StatementArgsRecorder{}
	served := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{Tracer: recorder})
	rig := seenRig{handler: served.Handler, database: served.Database, deps: served.Deps, agentOf: served.AgentOf}
	apitest.CreateTestProject(t, rig.handler, countsPublicProject, countsPrivateProject)
	agents := []string{"public", "marked public", "private", "marked private", "marked unknown", "unknown", apitest.BrokerTestSession}
	writers := append(slices.Clone(agents), "only a writer, public", "only a writer, private")
	each := func(name string) string { return `unnest('{` + strings.Join(agents, ",") + `}'::text[]) ` + name }
	eachWriter := func(name string) string { return `unnest('{"` + strings.Join(writers, `","`) + `"}'::text[]) ` + name }
	storetest.SeedWithoutTriggers(t, rig.database,
		`insert into session_projects (session_id, project_key) select agent, case when agent like '%private' then '`+countsPrivateProject+`' else '`+countsPublicProject+`' end
			from `+eachWriter("agent")+` where agent not like '%unknown'`,
		`insert into session_owners (session_id, login) select session_id, 'alice' from session_projects`,
		`insert into session_projects_filled default values on conflict do nothing`,
		`insert into comments (id, direct_session_id, author, body)
			select md5(agent || ' by ' || coalesce(writer, 'the person') || ': ' || body)::uuid, agent,
				jsonb_strip_nulls(jsonb_build_object('kind', 'user', 'id', '`+seenReader+`', 'act', jsonb_build_object('session', writer))), body
			from `+each("agent")+`, (select * from `+eachWriter("writer")+` union all select null) writers, unnest('{dismissed,unread}'::text[]) body`,
		`insert into comments (direct_session_id, author, body, reply_to)
			select root.direct_session_id, jsonb_build_object('kind', 'session', 'id', answerer), 'Yes.', root.id from comments root, `+each("answerer"),
		`insert into user_threads (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
			select '`+seenReader+`', id, 'comment', direct_session_id, '2026-01-01', now() from comments where body = 'dismissed'`,
		`insert into comments (direct_session_id, author, body)
			select agent, jsonb_build_object('kind', 'session', 'id', author, 'act', jsonb_build_object('session', writer)), 'Ready?' from `+each("agent")+`, `+each("author")+`, `+each("writer"),
		`insert into user_agents (login, session_id, read_through) select '`+seenReader+`', agent, '2026-01-01' from `+each("agent")+` where agent like 'marked %'`)
	passed := func(viewer any, columns, statement string, args ...any) []string {
		t.Helper()
		rows, err := rig.database.Pool.Query(t.Context(), `select `+columns+` from `+statement, append([]any{viewer}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		answers, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		slices.Sort(answers)
		return answers
	}
	require := func(who string, ownSignIn bool, send func(method, path string, body any) *httptest.ResponseRecorder) {
		t.Helper()
		messages := []string{}
		for _, mark := range apitest.DecodeBody[core.PageForTest[apiMoveInbox.MarkV2ForTest]](t,
			apitest.WantStatus(t, who+" reads the marks of messages", send(http.MethodGet, "/api/v2/me/marks?kind=message&limit=100", nil), http.StatusOK)).Items {
			messages = append(messages, mark.ID)
		}
		sent := recorder.Matching("r.dismissed_at is not null", "visible_session")
		if len(sent) == 0 {
			t.Fatalf("%s reads the marks of messages by no statement that asks who sees them", who)
		}
		viewer := sent[len(sent)-1].Args[3]
		judged := passed(viewer, `id::text`, `comments root where `+access.ConversationClause("root", "$1"))
		if among := passed(viewer, `id::text`, `(with `+access.AskedSessions(`select unnest('{public,private}'::text[])`, "$1")+`
				select id from comments root where `+access.ConversationClauseAmongAsked("root", "$1")+`) among`); !slices.Equal(among, judged) {
			t.Errorf("for %s, ConversationClauseAmongAsked passes %d posts, and ConversationClause passes %d", who, len(among), len(judged))
		}
		want := passed(viewer, `id::text`, `comments root where body = 'dismissed' and `+access.ConversationClause("root", "$1"))
		if !slices.Equal(messages, want) {
			t.Errorf("%s reads the marks of %d messages, and the access rule passes %d: %v and %v", who, len(messages), len(want), messages, want)
		}
		if all := len(agents) * (len(writers) + 1); len(want) == 0 || len(want) == all {
			t.Errorf("the access rule passes %d of %d conversations to %s, want some and not all", len(want), all, who)
		}
		unread := passed(viewer, `agent || ' ' || unread`, `(
				select agent, (select count(*) from comments reply join comments root on root.id = reply.reply_to
					where root.direct_session_id = agent and root.body = 'unread' and `+access.ConversationClause("root", "$1")+` and `+access.PostClause("reply", "$1")+`) as unread
				from unnest($2::text[]) agent) asked
			where (unread > 0 or agent like 'marked %') and ($3 or `+access.PartyClause("array['session:' || agent]", "$1")+`)`, agents, ownSignIn)
		for path, read := range agentStateRoutes {
			counts := []string{}
			for agent, count := range read(t, apitest.WantStatus(t, who+" reads "+path, send(http.MethodGet, path, nil), http.StatusOK)) {
				counts = append(counts, fmt.Sprintf("%s %d", agent, count))
			}
			if slices.Sort(counts); !slices.Equal(counts, unread) {
				t.Errorf("%s reads the unread replies %v in %s, and the access rule passes %v", who, counts, path, unread)
			}
		}
		judgedAgent, readReply := regexp.MustCompile(`^party(_\d+)?$`), regexp.MustCompile(`^(written|own|alike)(_\d+)?$`)
		ofReply := func(nodes []explaintest.Node, judged, relation int) bool {
			for at := nodes[judged].Parent; at > relation; at = nodes[at].Parent {
				if readReply.MatchString(nodes[at].Alias) {
					return true
				}
			}
			return false
		}
		for relation, statements := range map[string][]storetest.RecordedStatement{"marked": sent, "first_post_without_mark": recorder.Matching("first_post_without_mark")} {
			if len(statements) == 0 {
				t.Errorf("for %s, no statement holds the relation %s", who, relation)
				continue
			}
			statement := statements[len(statements)-1]
			judgedAlone := func(sql string) (agents float64) {
				plan, _ := explaintest.AnalyzedPlan(t, t.Context(), rig.database.Pool, sql, statement.Args...)
				nodes := explaintest.Nodes(t, plan)
				for at, node := range nodes {
					if node.CTE != relation {
						continue
					}
					for _, below := range explaintest.Subtree(nodes, at) {
						if judgedAgent.MatchString(nodes[below].Alias) && !ofReply(nodes, below, at) {
							agents += nodes[below].Loops
						}
					}
				}
				return agents
			}
			if alone := judgedAlone(statement.SQL); alone > 0 {
				t.Errorf("for %s, %.0f agents of the first posts in %s were judged one by one, want all asked at once", who, alone, relation)
			}
			if judgedAlone(strings.Replace(statement.SQL, "where asked.id is not null", "where false", 1)) == 0 {
				t.Errorf("for %s, no agent of the first posts in %s counts as judged alone where the statement asks about none at once", who, relation)
			}
		}
	}
	rig.makePrivate(t)
	person := func(method, path string, body any) *httptest.ResponseRecorder { return rig.send(t, method, path, body) }
	require("a member of the private project", true, person)
	require("their agent for the public project", false, rig.agentOf(t, seenReader, countsPublicProject))
	rig.revoke(t)
	require("a person outside the private project", true, person)
}

var conversedAgents = []string{"read", "cleared", "both", "pinned", "crowded", "known"}

func seedConversations(t *testing.T, rig seenRig, name, writer, at, from string) {
	t.Helper()
	storetest.SeedWithoutTriggers(t, rig.database,
		`insert into comments (id, direct_session_id, author, body, created_at)
			select md5('`+name+` ' || agent || n)::uuid, agent, jsonb_build_object('kind', 'user', 'id', `+writer+`), 'Ready?', `+at+from,
		`insert into comments (id, direct_session_id, author, body, created_at, reply_to)
			select md5('answer to `+name+` ' || agent || n)::uuid, agent, jsonb_build_object('kind', 'session', 'id', agent), 'Yes.', `+at+` + interval '1 minute',
				md5('`+name+` ' || agent || n)::uuid`+from)
}

func growAnsweredConversations(t *testing.T, rig seenRig, from, to int) {
	t.Helper()
	seedConversations(t, rig, "old", `case when agent = 'crowded' then 'carol' when n % 2 = 0 then 'Bob@Example.com' else '`+seenReader+`' end`,
		`timestamptz '2026-01-01' + n * interval '1 second'`,
		fmt.Sprintf(` from unnest(array['read', 'cleared', 'both', 'crowded']) agent, generate_series(%d, %d) n`, from, to))
	apitest.VacuumUntilAllVisible(t, rig.database, "comments")
}

func seedConversationsWithAgents(t *testing.T, rig seenRig) {
	t.Helper()
	agents := `unnest('{` + strings.Join(conversedAgents, ",") + `}'::text[]) agent`
	seedConversations(t, rig, "new", `'Bob@Example.com'`, `timestamptz '2026-03-01'`, ` from `+agents+`, generate_series(1, 2) n where n = 1 or agent <> 'known'`)
	seedConversations(t, rig, "another", `'carol'`, `timestamptz '2026-03-02'`, ` from `+agents+`, generate_series(1, 1) n`)
	storetest.SeedWithoutTriggers(t, rig.database,
		`insert into comments (direct_session_id, author, body, created_at, reply_to)
			select agent, '{"kind":"user","id":"`+seenReader+`"}', 'Thanks.', '2026-03-03', md5('new ' || agent || 1)::uuid from `+agents,
		`insert into user_agent_reply_read (login, session_id, reply_id) select '`+seenReader+`', agent, md5('answer to new ' || agent || 1)::uuid from `+agents,
		`insert into user_agents (login, session_id, read_through, cleared_before, pinned_at) values
			('`+seenReader+`', 'read', '2026-02-01', null, null), ('`+seenReader+`', 'cleared', null, '2026-02-01', null),
			('`+seenReader+`', 'both', '2026-02-01', '2026-01-01', null), ('`+seenReader+`', 'pinned', null, null, now()),
			('carol', 'crowded', now(), null, null)`,
		`insert into session_projects (session_id, project_key) select agent, '`+countsPublicProject+`' from `+agents,
		`insert into session_owners (session_id, login) select agent, 'carol' from `+agents,
		`insert into session_projects_filled default values on conflict do nothing`)
}

var agentStateRoutes = map[string]func(*testing.T, *httptest.ResponseRecorder) map[string]int{
	"/api/v1/me/agents/state": func(t *testing.T, response *httptest.ResponseRecorder) map[string]int {
		counts := map[string]int{}
		for session, state := range apitest.DecodeBody[apiMoveInbox.UserAgentStatesForTest](t, response) {
			counts[session] = state.UnreadReplies
		}
		return counts
	},
	"/api/v2/me/marks?kind=agent": func(t *testing.T, response *httptest.ResponseRecorder) map[string]int {
		counts := map[string]int{}
		for _, mark := range apitest.DecodeBody[core.PageForTest[apiMoveInbox.MarkV2ForTest]](t, response).Items {
			counts[mark.ID] = *mark.UnreadReplies
		}
		return counts
	},
}

func rowsOfAgentStates(
	t *testing.T, rig seenRig, recorder *storetest.StatementArgsRecorder, who, path string,
	read func(*testing.T, *httptest.ResponseRecorder) map[string]int, send func(method, path string, body any) *httptest.ResponseRecorder,
) (rows float64) {
	t.Helper()
	before := len(recorder.Matching("user_agent_reply_read"))
	got := read(t, apitest.WantStatus(t, who+" reads "+path, send(http.MethodGet, path, nil), http.StatusOK))
	want := map[string]int{"read": 1, "cleared": 1, "both": 1, "pinned": 1, "crowded": 1}
	if !maps.Equal(got, want) {
		t.Errorf("%s reads the unread replies %v in %s, want %v", who, got, path, want)
	}
	for _, statement := range recorder.Matching("user_agent_reply_read")[before:] {
		plan, _ := apitest.AnalyzePlan(t, rig.database, statement.SQL, statement.Args...)
		rows += plan.RowsRead("comments")
	}
	if rows == 0 {
		t.Errorf("%s reads %s from no post", who, path)
	}
	return rows
}
