//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestAFullMemberSeesTheAgentsThatNeverUsedAPrivateProject(t *testing.T) {
	t.Parallel()
	const (
		member, outsider, heir = apitest.BrokerTestPerson, "outsider@example.com", "heir@example.com"
		publicProject          = apitest.BrokerTestProject
		privateProject         = apitest.PrivateTestProject

		outsiders  = "ses_a_outsiders_own"
		publicOnly = "ses_b_public_only"
		unknown    = "ses_c_unknown"
		unrecorded = "ses_d_unrecorded"
		usedLater  = "ses_e_used_private_later"
		wroteBoth  = "ses_f_wrote_in_both"
		readPast   = "ses_g_read_the_past"
		readDirect = "ses_h_read_its_conversation"
		lostAll    = "ses_i_token_lost_its_list"
		lostOne    = "ses_j_token_lost_one_of_two"
		namedAll   = "ses_k_named_after_the_whole_loss"
		namedOne   = "ses_l_named_after_one_loss"
	)
	agents := []string{outsiders, publicOnly, unknown, unrecorded, usedLater, wroteBoth, readPast, readDirect, lostAll, lostOne, namedAll, namedOne}
	var ended atomic.Bool
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sessions := []map[string]any{}
		if !ended.Load() {
			for _, agent := range agents {
				sessions = append(sessions, map[string]any{"session_id": agent, "title": agent, "machine_id": "example-listener", "last_seen": 200,
					"roles": []string{}, "capabilities": []string{"btw"}})
			}
		}
		roster, err := json.Marshal(sessions)
		if err != nil {
			t.Error(err)
		}
		switch {
		case r.URL.Path == "/v1/sessions":
			_, _ = w.Write(roster)
		case strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			apitest.WriteSessionRecord(t, w, string(roster), strings.TrimPrefix(r.URL.Path, "/v1/registry/"))
		case r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"` + publicOnly + `"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	testcleanup.Add(t, listener.Close)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, heir, "full", "")
	issues := map[string]string{
		publicProject:  rig.Issue(t, publicProject, "An issue of the public project", nil),
		privateProject: rig.Issue(t, privateProject, "An issue of the private project", nil),
	}

	tokenOf := func(agent, person, project string) string {
		answer := apitest.LiveNamedToken(rig.Caller.Jkt)
		answer.Session, answer.Person, answer.Projects = agent, person, []string{project}
		token := "token-of-" + agent + "-for-" + project
		rig.Broker.Says(token, answer)
		return token
	}
	comment := func(agent, person, project string) *httptest.ResponseRecorder {
		return rig.Send(t, tokenOf(agent, person, project), http.MethodPost, "/api/v1/issues/"+issues[project]+"/comments", map[string]any{"body": "A note."})
	}
	for _, work := range []struct{ agent, person, project string }{
		{outsiders, outsider, publicProject}, {publicOnly, member, publicProject}, {usedLater, member, publicProject},
		{wroteBoth, member, publicProject}, {wroteBoth, member, privateProject},
		{readPast, member, publicProject}, {readDirect, member, publicProject},
	} {
		apitest.WantStatus(t, work.agent+" writes in "+work.project, comment(work.agent, work.person, work.project), http.StatusCreated)
		apitest.SeedExec(t, rig.Database, "record where "+work.agent+" wrote", `insert into session_projects (session_id, project_key) values ($1, $2)`, work.agent, work.project)
	}
	apitest.SeedExec(t, rig.Database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	conversations := map[string]string{}
	for _, agent := range agents {
		sent := apitest.PostAgentMessage(t, rig.Handler, agent, map[string]any{"body": "A question.", "delivery": "btw"}, member)
		conversations[agent] = apitest.DecodeBody[model.Message](t, apitest.WantStatus(t, "ask "+agent, sent, http.StatusCreated)).ID
	}
	mint := func(name string, scopes []string, projects ...string) string {
		minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/me/agent-tokens",
			map[string]any{"name": name, "scopes": scopes, "projects": projects}, member)
		return apitest.DecodeBody[apitest.AgentTokenResponse](t, apitest.WantStatus(t, "mint "+name, minted, http.StatusCreated)).Token
	}
	personal := mint("a token for the public project", []string{model.ScopePerson}, publicProject)
	personForBoth := mint("a person's token for both projects", []string{model.ScopePerson}, publicProject, privateProject)
	agentForBoth := mint("an agent's token for both projects", []string{}, publicProject, privateProject)
	held := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	held.Session, held.Person, held.Projects = publicOnly, member, []string{publicProject}
	const heldToPublic = "token-of-the-members-agent"
	rig.Broker.Says(heldToPublic, held)
	rig.MakePrivate(t)

	atBrowser := func(login string) func(path string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
		}
	}
	readers := map[string]func(path string) *httptest.ResponseRecorder{
		"the member": atBrowser(member), "the outsider": atBrowser(outsider), "the heir": atBrowser(heir),
		"the member's token for the public project": func(path string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, personal)
		},
		"the member's agent in the public project": func(path string) *httptest.ResponseRecorder {
			return rig.Send(t, heldToPublic, http.MethodGet, path, nil)
		},
	}
	type listed struct {
		SessionID string `json:"session_id"`
	}
	check := func(t *testing.T, privateReader string, ofPublic, ofPrivate []string) {
		t.Helper()
		for name, get := range readers {
			want := ofPublic
			if name == privateReader {
				want = ofPrivate
			}
			wantListed := want
			if ended.Load() {
				wantListed = nil
			}
			for _, path := range []string{"/api/v1/agents", "/api/v2/agents", "/api/v2/agents/states?id=" + strings.Join(agents, "&id=")} {
				response := apitest.WantStatus(t, name+" lists "+path, get(path), http.StatusOK)
				var rows []listed
				if path == "/api/v1/agents" {
					rows = apitest.DecodeBody[[]listed](t, response)
				} else {
					rows = apitest.DecodeBody[core.PageForTest[listed]](t, response).Items
				}
				var found []string
				for _, row := range rows {
					found = append(found, row.SessionID)
				}
				slices.Sort(found)
				if !slices.Equal(found, wantListed) {
					t.Errorf("%s finds %q in %s, want %q", name, found, path, wantListed)
				}
			}
			for _, agent := range agents {
				reads := slices.Contains(want, agent)
				if response := get("/api/v1/messages/" + conversations[agent]); (response.Code == http.StatusOK) != reads {
					t.Errorf("%s asks for the conversation with %s: %d %s, want it: %t", name, agent, response.Code, response.Body, reads)
				}
			}
		}
	}

	t.Run("before an agent of the public project uses the private one", func(t *testing.T) {
		check(t, "the member", []string{outsiders, publicOnly, usedLater, readPast, readDirect}, []string{outsiders, publicOnly, usedLater, wroteBoth, readPast, readDirect})
	})
	testserver.PresentWhoami(t, rig.BrokerTokenRig, rig.Caller, tokenOf(usedLater, member, privateProject))
	if use := testserver.ReadSessionUse(t, rig.Database, usedLater); core.Deref(use.Project) != publicProject {
		t.Fatalf("%s belongs to %q, want %s still", usedLater, core.Deref(use.Project), publicProject)
	}
	ofPublic, ofPrivate := []string{outsiders, publicOnly, readPast, readDirect}, []string{outsiders, publicOnly, usedLater, wroteBoth, readPast, readDirect}
	t.Run("once its credential named the private project", func(t *testing.T) {
		check(t, "the member", ofPublic, ofPrivate)
	})
	for _, loss := range []struct {
		proven, named string
		kept          []string
	}{{lostAll, namedAll, []string{}}, {lostOne, namedOne, []string{publicProject}}} {
		answer := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
		answer.Session, answer.Person = loss.proven, outsider
		answer.Projects, answer.IssuedProjects = loss.kept, slices.Concat(loss.kept, []string{privateProject})
		rig.Broker.Says("token-of-"+loss.proven, answer)
		testserver.PresentWhoami(t, rig.BrokerTokenRig, rig.Caller, "token-of-"+loss.proven)
		if err := core.ServerRecordNamedSessionForTest(rig.Served.Server, t.Context(), model.Actor{
			Owner: new(outsider), Credential: &model.Credential{Projects: loss.kept, LostProjects: []string{privateProject}},
		}, loss.named); err != nil {
			t.Fatalf("name %s: %v", loss.named, err)
		}
	}
	ofPrivate = append(ofPrivate, lostAll, lostOne, namedAll, namedOne)
	t.Run("after the first use of agents whose tokens had lost the private project", func(t *testing.T) {
		check(t, "the member", ofPublic, ofPrivate)
	})
	cut := apitest.DatabaseCut(t, rig.Database)
	testserver.SafeHorizon(t, rig.Served)
	for _, read := range []struct{ name, agent, path, token string }{
		{"a read of the past", readPast, testserver.WithAsOf(t, "/api/v1/inbox?project="+privateProject+"&session="+readPast, cut), personForBoth},
		{"a read of its direct conversation", readDirect, "/api/v1/messages/" + conversations[readDirect] + "?session=" + readDirect, agentForBoth},
	} {
		apitest.WantStatus(t, read.name, apitest.AgentRequest(t, rig.Handler, http.MethodGet, read.path, nil, read.token), http.StatusOK)
		ofPublic = slices.DeleteFunc(ofPublic, func(agent string) bool { return agent == read.agent })
		t.Run("after "+read.name+" under a token for the private project", func(t *testing.T) {
			check(t, "the member", ofPublic, ofPrivate)
		})
	}
	apitest.SeedExec(t, rig.Database, "refuse each write of a session's use", `alter table agent_sessions add constraint test_use_refused check (false) not valid`)
	apitest.WantStatus(t, unrecorded+"'s first use", comment(unrecorded, member, privateProject), http.StatusInternalServerError)
	apitest.SeedExec(t, rig.Database, "take the writes of a session's use again", `alter table agent_sessions drop constraint test_use_refused`)
	t.Run("after a first use that could not be recorded", func(t *testing.T) {
		check(t, "the member", ofPublic, ofPrivate)
	})
	ended.Store(true)
	testserver.ExpireStoredRoster(t, rig.Served)
	t.Run("once the agents ended", func(t *testing.T) {
		check(t, "the member", ofPublic, ofPrivate)
	})
	apitest.AccessWrite(t, rig.Database, "give the private project to its heir", func(tx pgx.Tx) error {
		_, _, err := access.SetOwner(t.Context(), tx, rig.Deps.Events, privateProject, heir, model.Actor{Kind: "user", ID: member})
		return err
	})
	t.Run("once the member gave the private project away", func(t *testing.T) {
		check(t, "the heir", ofPublic, ofPrivate)
	})
}
