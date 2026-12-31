//go:build testhooks

package conversations_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type keptSightQuestions struct {
	asked   atomic.Int64
	refused atomic.Bool
}

func (q *keptSightQuestions) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ofGroup := strings.Contains(data.SQL, access.RosterSessionsSQL) && slices.ContainsFunc(data.Args, func(arg any) bool {
		viewer, bound := arg.([]byte)
		return bound && bytes.Contains(viewer, []byte(`"person":null,"session":null`))
	})
	if !ofGroup {
		return ctx
	}
	q.asked.Add(1)
	if !q.refused.Load() {
		return ctx
	}
	past, cancel := context.WithDeadline(ctx, time.Now().Add(-time.Second))
	cancel()
	return past
}

func (*keptSightQuestions) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestTheAgentsPagesAnswerWhatTheAccessRuleDoes reads GET /api/v2/agents to its end in pages of two for each
// kind of reader, and holds the pages and their total to GET /api/v1/agents, which asks the access rule
// about every agent in each request. An agent that turned hidden is on no page at once, and its place is
// filled; the total, and an agent that turned visible, may be as old as the kept answer.
func TestTheAgentsPagesAnswerWhatTheAccessRuleDoes(t *testing.T) {
	t.Parallel()
	const (
		member, outsider, limited     = apitest.BrokerTestPerson, "outsider@example.com", "limited@example.com"
		publicProject, privateProject = apitest.BrokerTestProject, apitest.PrivateTestProject

		turnsHidden, turnsVisible, isTheAgent, inAPod, unrecorded = "ses_c", "ses_f", "ses_k", "ses_l", "ses_j"
	)
	agents := map[string]string{
		"ses_a": publicProject, "ses_b": publicProject, turnsHidden: publicProject, "ses_d": publicProject, "ses_e": publicProject,
		turnsVisible: privateProject, "ses_g": publicProject, "ses_h": publicProject, "ses_i": privateProject, unrecorded: "",
		isTheAgent: privateProject, inAPod: "",
	}
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/sessions" {
			http.NotFound(w, r)
			return
		}
		sessions := []map[string]any{}
		for agent := range agents {
			sessions = append(sessions, map[string]any{"session_id": agent, "title": agent, "machine_id": "example-listener", "last_seen": 200,
				"roles": []string{}, "capabilities": []string{}})
		}
		_ = json.NewEncoder(w).Encode(sessions)
	}))
	testcleanup.Add(t, listener.Close)
	questions := &keptSightQuestions{}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: listener.URL, Tracer: questions,
		PodView: &apitest.FakePodReader{BindingsField: map[string]podview.Binding{inAPod: {Pod: "example-pod", Owner: outsider}}}})
	rig.Served.Rosters.Ttl = apitest.PastTheRun
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, "restricted", publicProject)
	place := func(agent, project string) {
		t.Helper()
		apitest.SeedExec(t, rig.Database, "place "+agent+" in "+project, `insert into session_projects (session_id, project_key) values ($1, $2)`, agent, project)
	}
	for agent, project := range agents {
		if project != "" {
			place(agent, project)
		}
	}
	const fill = `insert into session_projects_filled default values`
	apitest.SeedExec(t, rig.Database, "mark the session pairs filled", fill)
	personal := apitest.DecodeBody[apitest.AgentTokenResponse](t, apitest.WantStatus(t, "mint a personal token",
		apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/me/agent-tokens",
			map[string]any{"name": "for the public project", "scopes": []string{model.ScopePerson}, "projects": []string{publicProject}}, member), http.StatusCreated)).Token
	inSession, ofPerson := apitest.LiveNamedToken(rig.Caller.Jkt), apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	inSession.Session, ofPerson.Projects = isTheAgent, []string{publicProject}
	rig.Broker.Says("token-of-the-agent", inSession)
	rig.Broker.Says("token-of-the-person", ofPerson)
	rig.MakePrivate(t)

	atSignIn := func(login string) func(path string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
		}
	}
	withToken := func(token string) func(path string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder { return rig.Send(t, token, http.MethodGet, path, nil) }
	}
	readers := []struct {
		name string
		get  func(path string) *httptest.ResponseRecorder
		own  string
	}{
		{"a member of the private project", atSignIn(member), ""},
		{"a person outside it, with a pod of their own", atSignIn(outsider), inAPod},
		{"a limited member", atSignIn(limited), ""},
		{"an agent as its session", withToken("token-of-the-agent"), isTheAgent},
		{"an agent for its person", withToken("token-of-the-person"), ""},
		{"a personal token", func(path string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, personal)
		}, ""},
	}
	const groups = 3
	type listed struct {
		SessionID string `json:"session_id"`
	}
	idsOf := func(rows []listed) []string {
		ids := make([]string, len(rows))
		for index, row := range rows {
			ids[index] = row.SessionID
		}
		return ids
	}
	check := func(t *testing.T, late string) {
		t.Helper()
		for _, reader := range readers {
			want := idsOf(apitest.DecodeBody[[]listed](t, apitest.WantStatus(t, reader.name+" lists the agents", reader.get("/api/v1/agents"), http.StatusOK)))
			slices.Sort(want)
			var paged []string
			for full := true; full; {
				path := "/api/v2/agents?sort=session_id&limit=2"
				if len(paged) > 0 {
					path += "&after=" + paged[len(paged)-1]
				}
				page := apitest.DecodeBody[core.PageForTest[listed]](t, apitest.WantStatus(t, reader.name+" lists "+path, reader.get(path), http.StatusOK))
				if page.Total != len(want) && (late == "" || max(page.Total, len(want))-min(page.Total, len(want)) != 1) {
					t.Errorf("%s finds a total of %d in %s, want %d", reader.name, page.Total, path, len(want))
				}
				paged, full = append(paged, idsOf(page.Items)...), len(page.Items) == 2
			}
			seen := slices.Equal(paged, want)
			if !seen && late == turnsVisible {
				seen = slices.Equal(paged, slices.DeleteFunc(slices.Clone(want), func(agent string) bool { return agent == turnsVisible }))
			}
			if !seen {
				t.Errorf("%s finds %q in pages that end at the first short one, want %q", reader.name, paged, want)
			}
		}
	}
	expire := func() { core.AgeKeptSightsForTest(&rig.Served.KeptSights, 2*rig.Served.Rosters.Ttl) }

	check(t, "")
	for _, reader := range readers {
		answer := apitest.WantStatus(t, reader.name+" lists the agents", reader.get("/api/v2/agents"), http.StatusOK).Body.String()
		if reader.own != "" && !strings.Contains(answer, reader.own) || strings.Contains(answer, unrecorded) {
			t.Errorf("%s lists %s, want %q in it and not %q", reader.name, answer, reader.own, unrecorded)
		}
	}
	if asked := questions.asked.Load(); asked != groups {
		t.Errorf("%d readers of %d groups asked the rule about every agent %d times, want once for each group", len(readers), groups, asked)
	}

	place(turnsHidden, privateProject)
	t.Run("an agent turned hidden", func(t *testing.T) { check(t, turnsHidden) })
	expire()
	t.Run("an agent turned hidden, asked anew", func(t *testing.T) { check(t, "") })
	apitest.SeedExec(t, rig.Database, "an agent turns visible", `update session_projects set project_key = $2 where session_id = $1`, turnsVisible, publicProject)
	t.Run("an agent turned visible", func(t *testing.T) { check(t, turnsVisible) })
	expire()
	t.Run("an agent turned visible, asked anew", func(t *testing.T) { check(t, "") })

	apitest.SeedExec(t, rig.Database, "take the mark of filled pairs away", `delete from session_projects_filled`)
	t.Run("without the mark of filled pairs", func(t *testing.T) { check(t, "") })
	apitest.SeedExec(t, rig.Database, "mark the session pairs filled again", fill)
	expire()

	t.Run("while the renewing question fails", func(t *testing.T) {
		check(t, "")
		before := questions.asked.Load()
		questions.refused.Store(true)
		core.AgeKeptSightsForTest(&rig.Served.KeptSights, rig.Served.Rosters.Ttl)
		check(t, "")
		core.AwaitKeptSightsForTest(&rig.Served.KeptSights)
		if questions.asked.Load() == before {
			t.Error("no reader of an answer that is old enough asked for a new one")
		}
		core.AgeKeptSightsForTest(&rig.Served.KeptSights, rig.Served.Rosters.Ttl)
		for _, reader := range readers {
			if answer := reader.get("/api/v2/agents"); answer.Code < http.StatusInternalServerError {
				t.Errorf("%s, whose kept answer is too old: %d %s, want the refusal of the failed question", reader.name, answer.Code, answer.Body.String())
			}
		}
		questions.refused.Store(false)
		check(t, "")
	})
	t.Run("an answer renewed beside the reads", func(t *testing.T) {
		place("ses_b", privateProject)
		core.AgeKeptSightsForTest(&rig.Served.KeptSights, rig.Served.Rosters.Ttl)
		for _, reader := range readers {
			apitest.WantStatus(t, reader.name+" lists the agents", reader.get("/api/v2/agents"), http.StatusOK)
		}
		core.AwaitKeptSightsForTest(&rig.Served.KeptSights)
		check(t, "")
	})
}
