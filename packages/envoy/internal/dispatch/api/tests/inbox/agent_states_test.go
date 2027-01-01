//go:build testhooks

package inbox_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveInbox "github.com/sjawhar/envoy/internal/dispatch/api/inbox"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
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
		`insert into user_agent_read (login, session_id, read_through) values ('`+seenReader+`', 'read', '2026-02-01'), ('`+seenReader+`', 'both', '2026-02-01'), ('carol', 'crowded', now())`,
		`insert into user_agent_state (login, session_id, cleared_before) values ('`+seenReader+`', 'cleared', '2026-02-01'), ('`+seenReader+`', 'both', '2026-01-01')`,
		`insert into user_agent_pin (login, session_id, pinned_at) values ('`+seenReader+`', 'pinned', now())`,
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
