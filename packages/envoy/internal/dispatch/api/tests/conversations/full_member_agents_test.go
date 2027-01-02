//go:build testhooks

package conversations_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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

		readAnswers   = "ses_i_read_its_answers"
		readChanges   = "ses_j_read_what_changed"
		readAnswersV2 = "ses_k_read_its_answers_v2"
		readAsPerson  = "ses_l_read_with_the_person_scope"
		readOnIssue   = "ses_m_read_on_an_issue"
		ofNobody      = "ses_n_of_no_known_person"

		hidden = "ses_o_hidden_with_no_credential"

		readOthersOnIssue = "ses_p_read_anothers_on_an_issue"
		readOthersDirect  = "ses_q_read_anothers_conversation"
	)
	readers := []string{readPast, readDirect, readAnswers, readChanges, readAnswersV2, readAsPerson, readOnIssue, ofNobody, readOthersOnIssue, readOthersDirect}
	agents := append([]string{outsiders, publicOnly, unknown, unrecorded, usedLater, wroteBoth}, readers...)
	var ended atomic.Bool
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: agentsListener(t, agents, publicOnly, &ended).URL})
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
		{readAnswers, member, publicProject}, {readChanges, member, publicProject}, {readAnswersV2, member, publicProject},
		{readAsPerson, member, publicProject}, {readOnIssue, member, publicProject},
		{readOthersOnIssue, member, publicProject}, {readOthersDirect, member, publicProject},
	} {
		apitest.WantStatus(t, work.agent+" writes in "+work.project, comment(work.agent, work.person, work.project), http.StatusCreated)
		apitest.SeedExec(t, rig.Database, "record where "+work.agent+" wrote", `insert into session_projects (session_id, project_key) values ($1, $2)`, work.agent, work.project)
	}
	apitest.SeedExec(t, rig.Database, "record where "+ofNobody+" wrote", `insert into session_projects (session_id, project_key) values ($1, $2)`, ofNobody, publicProject)
	apitest.SeedExec(t, rig.Database, "record where "+hidden+" wrote", `insert into session_projects (session_id, project_key) values ($1, $2)`, hidden, privateProject)
	apitest.SeedExec(t, rig.Database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	apitest.SeedExec(t, rig.Database, "make the rows that a migration makes of listed agents", `insert into agent_sessions (id, seen_before) values ($1, true), ($2, true)`, unknown, unrecorded)
	conversations := map[string]string{}
	for _, agent := range agents {
		sent := apitest.PostAgentMessage(t, rig.Handler, agent, map[string]any{"body": "A question.", "delivery": "btw"}, member)
		conversations[agent] = apitest.DecodeBody[model.Message](t, apitest.WantStatus(t, "ask "+agent, sent, http.StatusCreated)).ID
	}
	onIssue := apitest.CreateIssueMessage(t, rig.Handler, issues[publicProject], map[string]any{"body": "A question.", "target": "session:" + readOnIssue, "delivery": "btw"}, member).ID
	mint := func(name string, scopes []string, projects ...string) string {
		minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/me/agent-tokens",
			map[string]any{"name": name, "scopes": scopes, "projects": projects}, member)
		return apitest.DecodeBody[apitest.AgentTokenResponse](t, apitest.WantStatus(t, "mint "+name, minted, http.StatusCreated)).Token
	}
	personal := mint("a token for the public project", []string{model.ScopePerson}, publicProject)
	personForBoth := mint("a person's token for both projects", []string{model.ScopePerson}, publicProject, privateProject)
	agentForPublic := mint("an agent's token for the public project", []string{}, publicProject)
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
	callers := map[string]func(path string) *httptest.ResponseRecorder{
		"the member": atBrowser(member), "the outsider": atBrowser(outsider), "the heir": atBrowser(heir),
		"the member's token for the public project": func(path string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, personal)
		},
		"the member's agent in the public project": func(path string) *httptest.ResponseRecorder {
			return rig.Send(t, heldToPublic, http.MethodGet, path, nil)
		},
	}
	checkStep := func(t *testing.T, agent string, ofPublic, ofPrivate []string) {
		t.Helper()
		for name, get := range callers {
			want := ofPublic
			if name == "the member" {
				want = ofPrivate
			}
			wantAgentsListed(t, name, get, "/api/v1/agents", want)
			wantAgentsListed(t, name, get, "/api/v2/agents/states?id="+agent, slices.DeleteFunc(slices.Clone(want), func(other string) bool { return other != agent }))
			wantConversation(t, name, get, agent, conversations[agent], slices.Contains(want, agent))
		}
	}
	checkEverywhere := func(t *testing.T, privateReader string, ofPublic, ofPrivate []string) {
		t.Helper()
		wantAgentsFound(t, callers, agents, conversations, ended.Load(), privateReader, ofPublic, ofPrivate)
	}

	t.Run("before an agent of the public project uses the private one", func(t *testing.T) {
		checkEverywhere(t, "the member", append([]string{outsiders, publicOnly, usedLater}, readers...), append([]string{outsiders, publicOnly, usedLater, wroteBoth}, readers...))
	})
	testserver.PresentWhoami(t, rig.BrokerTokenRig, rig.Caller, tokenOf(usedLater, member, privateProject))
	if use := testserver.ReadSessionUse(t, rig.Database, usedLater); core.Deref(use.Project) != publicProject {
		t.Fatalf("%s belongs to %q, want %s still", usedLater, core.Deref(use.Project), publicProject)
	}
	ofPublic, ofPrivate := append([]string{outsiders, publicOnly}, readers...), append([]string{outsiders, publicOnly, usedLater, wroteBoth}, readers...)
	t.Run("once its credential named the private project", func(t *testing.T) {
		checkStep(t, usedLater, ofPublic, ofPrivate)
	})
	cut := apitest.DatabaseCut(t, rig.Database)
	testserver.SafeHorizon(t, rig.Served)
	cursor := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t,
		apitest.WantStatus(t, "read a cursor", atBrowser(member)("/api/v1/agents/"+publicOnly+"/answers"), http.StatusOK)).Cursor
	for _, look := range []struct {
		name, path, token string
		status            int
	}{
		{"an agent's token at another person's answers", "/api/v1/agents/" + outsiders + "/answers", agentForBoth, http.StatusForbidden},
		{"a person's token at another person's answers", "/api/v1/agents/" + outsiders + "/answers", personForBoth, http.StatusOK},
		{"a person's token at another person's answers in v2", "/api/v2/agents/" + outsiders + "/answers", personForBoth, http.StatusOK},
		{"a person's token at another person's conversation", "/api/v1/messages/" + conversations[outsiders] + "?session=" + outsiders, personForBoth, http.StatusOK},
		{"an agent's token at a hidden agent's answers", "/api/v1/agents/" + hidden + "/answers", agentForPublic, http.StatusOK},
		{"an agent's token at its answers with a wrong size", "/api/v1/agents/" + readAnswers + "/answers?max_chars=0", agentForBoth, http.StatusBadRequest},
		{"an agent's token at its answers with a wrong cursor", "/api/v1/agents/" + readChanges + "/answers?after=wrong", agentForBoth, http.StatusBadRequest},
		{"an agent's token at its conversation's history with a wrong time", "/api/v1/messages/" + conversations[readDirect] + "/history?session=" + readDirect + "&before=wrong", agentForBoth, http.StatusBadRequest},
		{"an agent's token at its conversation's corrections with a wrong position", "/api/v2/messages/" + conversations[readDirect] + "/corrections?session=" + readDirect + "&after=wrong", agentForBoth, http.StatusBadRequest},
		{"the member's browser at an unknown agent's answers", "/api/v1/agents/" + unknown + "/answers", "", http.StatusOK},
		{"the member's browser at an own agent's conversation", "/api/v1/messages/" + conversations[readAsPerson] + "?session=" + readAsPerson, "", http.StatusOK},
	} {
		if look.token == "" {
			apitest.WantStatus(t, look.name, atBrowser(member)(look.path), look.status)
			continue
		}
		apitest.WantStatus(t, look.name, apitest.AgentRequest(t, rig.Handler, http.MethodGet, look.path, nil, look.token), look.status)
	}
	t.Run("after looks at agents that nobody reads as", func(t *testing.T) {
		var recorded int
		if err := rig.Database.Pool.QueryRow(t.Context(), `select count(*) from agent_sessions where id = any($1) and used_without_list_by is not null`, []string{unknown, hidden}).Scan(&recorded); err != nil || recorded != 0 {
			t.Errorf("%d uses are recorded of the unknown and the hidden agent, %v; want none", recorded, err)
		}
		checkStep(t, outsiders, ofPublic, ofPrivate)
	})
	for _, read := range []struct{ name, agent, path, token string }{
		{"a read of the past", readPast, testserver.WithAsOf(t, "/api/v1/inbox?project="+privateProject+"&session="+readPast, cut), personForBoth},
		{"a read of its direct conversation", readDirect, "/api/v1/messages/" + conversations[readDirect] + "?session=" + readDirect, agentForBoth},
		{"a read of its answers", readAnswers, "/api/v1/agents/" + readAnswers + "/answers", agentForBoth},
		{"a read of what changed in its answers", readChanges, "/api/v1/agents/" + readChanges + "/answers?after=" + url.QueryEscape(cursor), agentForBoth},
		{"a read of its answers in v2", readAnswersV2, "/api/v2/agents/" + readAnswersV2 + "/answers", personForBoth},
		{"a read of its direct conversation with the person scope", readAsPerson, "/api/v2/messages/" + conversations[readAsPerson] + "?session=" + readAsPerson, personForBoth},
		{"a read of its message on an issue", readOnIssue, "/api/v1/messages/" + onIssue + "?session=" + readOnIssue, agentForBoth},
		{"a read of another agent's message on an issue", readOthersOnIssue, "/api/v1/messages/" + onIssue + "?session=" + readOthersOnIssue, agentForBoth},
		{"a read of another agent's direct conversation with the person scope", readOthersDirect, "/api/v2/messages/" + conversations[publicOnly] + "?session=" + readOthersDirect, personForBoth},
		{"a read of its answers by an agent of no known person", ofNobody, "/api/v1/agents/" + ofNobody + "/answers", agentForBoth},
	} {
		apitest.WantStatus(t, read.name, apitest.AgentRequest(t, rig.Handler, http.MethodGet, read.path, nil, read.token), http.StatusOK)
		ofPublic = slices.DeleteFunc(ofPublic, func(agent string) bool { return agent == read.agent })
		t.Run("after "+read.name+" under a token for the private project", func(t *testing.T) {
			checkStep(t, read.agent, ofPublic, ofPrivate)
		})
	}
	apitest.SeedExec(t, rig.Database, "refuse each write of a session's use", `alter table agent_sessions add constraint test_use_refused check (false) not valid`)
	apitest.WantStatus(t, unrecorded+"'s first use", comment(unrecorded, member, privateProject), http.StatusInternalServerError)
	apitest.SeedExec(t, rig.Database, "take the writes of a session's use again", `alter table agent_sessions drop constraint test_use_refused`)
	t.Run("after a first use that could not be recorded", func(t *testing.T) {
		checkEverywhere(t, "the member", ofPublic, ofPrivate)
	})
	ended.Store(true)
	testserver.ExpireStoredRoster(t, rig.Served)
	t.Run("once the agents ended", func(t *testing.T) {
		checkEverywhere(t, "the member", ofPublic, ofPrivate)
	})
	apitest.AccessWrite(t, rig.Database, "give the private project to its heir", func(tx pgx.Tx) error {
		_, _, err := access.SetOwner(t.Context(), tx, rig.Deps.Events, privateProject, heir, model.Actor{Kind: "user", ID: member})
		return err
	})
	t.Run("once the member gave the private project away", func(t *testing.T) {
		checkEverywhere(t, "the heir", ofPublic, ofPrivate)
	})
}

func TestAFullMemberFindsNoAgentWhoseTokenLostAPrivateProjectThatTheyAreNotOn(t *testing.T) {
	t.Parallel()
	const (
		member, outsider, heir = apitest.BrokerTestPerson, "outsider@example.com", "heir@example.com"
		publicProject          = apitest.BrokerTestProject
		privateProject         = apitest.PrivateTestProject

		publicOnly = "ses_a_public_only"
		lostAll    = "ses_b_token_lost_its_list"
		lostOne    = "ses_c_token_lost_one_of_two"
		namedAll   = "ses_d_named_after_the_whole_loss"
		namedOne   = "ses_e_named_after_one_loss"
	)
	agents := []string{publicOnly, lostAll, lostOne, namedAll, namedOne}
	var ended atomic.Bool
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: agentsListener(t, agents, publicOnly, &ended).URL})
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, heir, "full", "")
	apitest.SeedExec(t, rig.Database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	conversations := map[string]string{}
	for _, agent := range agents {
		sent := apitest.PostAgentMessage(t, rig.Handler, agent, map[string]any{"body": "A question.", "delivery": "btw"}, member)
		conversations[agent] = apitest.DecodeBody[model.Message](t, apitest.WantStatus(t, "ask "+agent, sent, http.StatusCreated)).ID
	}
	minted := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/me/agent-tokens",
		map[string]any{"name": "a token for the public project", "scopes": []string{model.ScopePerson}, "projects": []string{publicProject}}, member)
	personal := apitest.DecodeBody[apitest.AgentTokenResponse](t, apitest.WantStatus(t, "mint the member's token", minted, http.StatusCreated)).Token
	held := apitest.PersonScopedTokenAnswer(rig.Caller.Jkt)
	held.Session, held.Person, held.Projects = publicOnly, member, []string{publicProject}
	const heldToPublic = "token-of-the-members-agent"
	rig.Broker.Says(heldToPublic, held)
	rig.MakePrivate(t)
	testserver.PresentWhoami(t, rig.BrokerTokenRig, rig.Caller, heldToPublic)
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

	callers := map[string]func(path string) *httptest.ResponseRecorder{
		"the member's token for the public project": func(path string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodGet, path, nil, personal)
		},
		"the member's agent in the public project": func(path string) *httptest.ResponseRecorder {
			return rig.Send(t, heldToPublic, http.MethodGet, path, nil)
		},
	}
	for name, login := range map[string]string{"the member": member, "the outsider": outsider, "the heir": heir} {
		callers[name] = func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
		}
	}
	check := func(t *testing.T, privateReader string) {
		t.Helper()
		wantAgentsFound(t, callers, agents, conversations, ended.Load(), privateReader, []string{publicOnly}, agents)
	}
	t.Run("after their first use", func(t *testing.T) { check(t, "the member") })
	ended.Store(true)
	testserver.ExpireStoredRoster(t, rig.Served)
	t.Run("once the agents ended", func(t *testing.T) { check(t, "the member") })
	apitest.AccessWrite(t, rig.Database, "give the private project to its heir", func(tx pgx.Tx) error {
		_, _, err := access.SetOwner(t.Context(), tx, rig.Deps.Events, privateProject, heir, model.Actor{Kind: "user", ID: member})
		return err
	})
	t.Run("once the member gave the private project away", func(t *testing.T) { check(t, "the heir") })
}

func agentsListener(t *testing.T, agents []string, recipient string, ended *atomic.Bool) *httptest.Server {
	t.Helper()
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
			_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"` + recipient + `"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	testcleanup.Add(t, listener.Close)
	return listener
}

type listedAgent struct {
	SessionID string `json:"session_id"`
}

func wantAgentsListed(t *testing.T, name string, get func(path string) *httptest.ResponseRecorder, path string, want []string) {
	t.Helper()
	response := apitest.WantStatus(t, name+" lists "+path, get(path), http.StatusOK)
	var rows []listedAgent
	if path == "/api/v1/agents" {
		rows = apitest.DecodeBody[[]listedAgent](t, response)
	} else {
		rows = apitest.DecodeBody[core.PageForTest[listedAgent]](t, response).Items
	}
	var found []string
	for _, row := range rows {
		found = append(found, row.SessionID)
	}
	slices.Sort(found)
	if !slices.Equal(found, want) {
		t.Errorf("%s finds %q in %s, want %q", name, found, path, want)
	}
}

func wantConversation(t *testing.T, name string, get func(path string) *httptest.ResponseRecorder, agent, conversation string, reads bool) {
	t.Helper()
	const unknown = "00000000-0000-4000-8000-000000000000"
	response := get("/api/v1/messages/" + conversation)
	if reads {
		if response.Code != http.StatusOK {
			t.Errorf("%s asks for the conversation with %s: %d %s, want it", name, agent, response.Code, response.Body)
		}
		return
	}
	absent := apitest.WantStatus(t, name+" asks for a message that nobody wrote", get("/api/v1/messages/"+unknown), http.StatusNotFound)
	if got := strings.ReplaceAll(response.Body.String(), conversation, unknown); response.Code != absent.Code || got != absent.Body.String() {
		t.Errorf("%s asks for the conversation with %s: %d %s, want what a message that nobody wrote answers: %s", name, agent, response.Code, response.Body, absent.Body)
	}
}

func wantAgentsFound(t *testing.T, callers map[string]func(path string) *httptest.ResponseRecorder, agents []string, conversations map[string]string, ended bool, privateReader string, ofPublic, ofPrivate []string) {
	t.Helper()
	for name, get := range callers {
		want := ofPublic
		if name == privateReader {
			want = ofPrivate
		}
		wantListed := want
		if ended {
			wantListed = nil
		}
		for _, path := range []string{"/api/v1/agents", "/api/v2/agents", "/api/v2/agents/states?id=" + strings.Join(agents, "&id=")} {
			wantAgentsListed(t, name, get, path, wantListed)
		}
		var paged []string
		target := new("/api/v2/agents?sort=session_id&limit=2")
		for pages := 0; target != nil && pages < max(1, (len(wantListed)+1)/2); pages++ {
			page := apitest.DecodeBody[struct {
				core.PageForTest[listedAgent]
				Next *string `json:"next"`
			}](t, apitest.WantStatus(t, name+" lists a page", get(*target), http.StatusOK))
			if rows := min(len(wantListed)-2*pages, 2); len(page.Items) != rows || page.Total != len(wantListed) {
				t.Errorf("%s finds %d rows of %d at %s, want %d of %d", name, len(page.Items), page.Total, *target, rows, len(wantListed))
			}
			for _, row := range page.Items {
				paged = append(paged, row.SessionID)
			}
			target = page.Next
		}
		if !slices.Equal(paged, wantListed) || target != nil {
			t.Errorf("%s finds %q by the next of pages of two and then a next page %t, want %q and none", name, paged, target != nil, wantListed)
		}
		for _, agent := range agents {
			wantConversation(t, name, get, agent, conversations[agent], slices.Contains(want, agent))
		}
	}
}

func newPrivateAnswersFixture(t *testing.T) (f *testserver.AnswersFixture, token string) {
	t.Helper()
	f = testserver.NewAnswersFixture(t)
	token = apitest.MintPersonalToken(t, f.Handler, "alice", "an agent's token", []string{}).Token
	makeAnswersPrivate(t, f)
	return f, token
}

func makeAnswersPrivate(t *testing.T, f *testserver.AnswersFixture) {
	t.Helper()
	apitest.AccessWrite(t, f.Database, "make the project private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, f.Deps.Events, "ANS", "alice", model.BrowserActor("alice")); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, f.Deps.Events, "ANS", model.ProjectPrivate, model.BrowserActor("alice"))
		return err
	})
	apitest.SeedExec(t, f.Database, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
}

func TestTheAnswersOfAnAgentWithoutARecordShowOnlyWhileEveryProjectIsPublic(t *testing.T) {
	t.Parallel()
	const agent, hidden = apitest.AnswersSession, "ses_a_hidden_agent"
	f := testserver.NewAnswersFixture(t)
	cursor := f.List(t, agent, "").Cursor
	message := f.Direct(t, agent, map[string]any{"body": "Please check the server.", "delivery": "btw"}, "bob")
	f.Direct(t, hidden, map[string]any{"body": "Please check the server.", "delivery": "btw"}, "bob")
	f.PublishOutbox(t)
	testserver.SafeHorizon(t, f.Served)
	cut := apitest.DatabaseCut(t, f.Database)
	apitest.AwaitDatabasePast(t, f.Database, cut.Time())
	past := map[string]func(agent string) string{}
	for _, version := range []string{"v1", "v2"} {
		past[version] = func(agent string) string {
			return testserver.WithAsOf(t, "/api/"+version+"/agents/"+agent+"/answers", cut)
		}
	}
	check := func(when string, shown bool) {
		t.Helper()
		for _, path := range []string{"/api/v1/agents/" + agent + "/answers", "/api/v1/agents/" + agent + "/answers?after=" + url.QueryEscape(cursor), "/api/v2/agents/" + agent + "/answers", past["v1"](agent), past["v2"](agent)} {
			response := apitest.WantStatus(t, "the sender's read of "+path, apitest.DispatchRequest(t, f.Handler, http.MethodGet, path, nil, "bob"), http.StatusOK)
			if strings.Contains(response.Body.String(), message) != shown {
				t.Errorf("%s the sender's read of %s answers %s, want their message %s: %t", when, path, response.Body, message, shown)
			}
		}
	}
	check("while every project is public", true)
	makeAnswersPrivate(t, f)
	check("while a project is private", false)

	apitest.SeedExec(t, f.Database, "record where "+hidden+" wrote", `insert into session_projects (session_id, project_key) values ($1, 'ANS')`, hidden)
	for version, path := range past {
		answers := func(agent string) string {
			response := apitest.WantStatus(t, "the sender's read of "+path(agent), apitest.DispatchRequest(t, f.Handler, http.MethodGet, path(agent), nil, "bob"), http.StatusOK)
			return response.Header().Get(contracts.DispatchAsOfHeader) + response.Header().Get(contracts.DispatchAsOfAbsentHeader) + strings.ReplaceAll(response.Body.String(), agent, "the agent")
		}
		if ofUnknown, ofHidden := answers(agent), answers(hidden); ofUnknown != ofHidden {
			t.Errorf("at a past time %s answers %s for an agent without a record and %s for a hidden one, want one answer", version, ofUnknown, ofHidden)
		}
	}
}

func TestAnAgentThatNothingRecordsGetsItsMessageInItsFirstAnswers(t *testing.T) {
	t.Parallel()
	const agent, recordedFirst = apitest.AnswersSession, "The use was on record before the list was read."
	for name, read := range map[string]struct {
		path  func(cursor string) string
		items func(*testing.T, *httptest.ResponseRecorder) []displaymodel.SessionAnswerWithTrees
	}{
		"the list": {
			func(string) string { return "/api/v1/agents/" + agent + "/answers" },
			func(t *testing.T, response *httptest.ResponseRecorder) []displaymodel.SessionAnswerWithTrees {
				return apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, response).Items
			},
		},
		"the changes after a cursor before the message": {
			func(cursor string) string {
				return "/api/v1/agents/" + agent + "/answers?after=" + url.QueryEscape(cursor)
			},
			func(t *testing.T, response *httptest.ResponseRecorder) []displaymodel.SessionAnswerWithTrees {
				return apitest.DecodeBody[displaymodel.SessionAnswersChanges](t, response).Changed
			},
		},
		"the list in v2": {
			func(string) string { return "/api/v2/agents/" + agent + "/answers" },
			func(t *testing.T, response *httptest.ResponseRecorder) []displaymodel.SessionAnswerWithTrees {
				return apitest.DecodeBody[core.PageForTest[displaymodel.SessionAnswerWithTrees]](t, response).Items
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f, token := newPrivateAnswersFixture(t)
			cursor := f.List(t, agent, "").Cursor
			message := f.Direct(t, agent, map[string]any{"body": "Please check the server.", "delivery": "btw"}, "alice")
			f.PublishOutbox(t)
			testserver.SafeHorizon(t, f.Served)
			var recorded bool
			if err := f.Database.Pool.QueryRow(t.Context(), `select exists (select from agent_sessions where id = $1)
				or exists (select from session_owners where session_id = $1)
				or exists (select from session_projects where session_id = $1)`, agent).Scan(&recorded); err != nil || recorded {
				t.Fatalf("the agent is on record before its first read: %t, %v", recorded, err)
			}
			apitest.SeedExec(t, f.Database, "rewrite the agent's messages when its use is recorded", `
				create function test_use_recorded() returns trigger language plpgsql as $$ begin
					update public.messages set body = '`+recordedFirst+`' where target = 'session:' || new.id;
					return null;
				end $$`)
			apitest.SeedExec(t, f.Database, "on each record of a use", `create trigger test_use_recorded after insert on agent_sessions
				for each row execute function test_use_recorded()`)

			response := apitest.WantStatus(t, "the agent's first read", apitest.AgentRequest(t, f.Handler, http.MethodGet, read.path(cursor), nil, token), http.StatusOK)
			items := read.items(t, response)
			if len(items) != 1 || items[0].ID != message || items[0].Text != recordedFirst {
				t.Errorf("the first read answers %s, want the message %s as it stood once the use was on record", response.Body, message)
			}
		})
	}
}

func TestAnAgentsAnswersGoOnWithoutTheRecordOfItsUseOnlyWhereTheyAreWhole(t *testing.T) {
	t.Parallel()
	const agent = apitest.AnswersSession
	for name, given := range map[string]struct {
		public bool
		record string
		whole  bool
	}{
		"while a project is private, an agent that nothing records":     {},
		"while a project is private, an agent on record for its person": {record: `insert into agent_sessions (id, person) values ($1, 'alice')`, whole: true},
		"while a project is private, an agent on record for no person":  {record: `insert into agent_sessions (id) values ($1)`, whole: true},
		"while every project is public, an agent that nothing records":  {public: true, whole: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := testserver.NewAnswersFixture(t)
			token := apitest.MintPersonalToken(t, f.Handler, "alice", "an agent's token", []string{}).Token
			if !given.public {
				makeAnswersPrivate(t, f)
			}
			cursor := f.List(t, agent, "").Cursor
			message := f.Direct(t, agent, map[string]any{"body": "Please check the server.", "delivery": "btw"}, "alice")
			f.PublishOutbox(t)
			testserver.SafeHorizon(t, f.Served)
			if given.record != "" {
				apitest.SeedExec(t, f.Database, "put the agent on record", given.record, agent)
			}
			reads := func(when string, whole bool) {
				t.Helper()
				for _, path := range []string{"/api/v1/agents/" + agent + "/answers?after=" + url.QueryEscape(cursor), "/api/v1/agents/" + agent + "/answers", "/api/v2/agents/" + agent + "/answers"} {
					response := apitest.AgentRequest(t, f.Handler, http.MethodGet, path, nil, token)
					if whole {
						if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), message) {
							t.Errorf("%s the agent's read of %s answers %d %s, want the message %s", when, path, response.Code, response.Body, message)
						}
						continue
					}
					if response.Code != http.StatusInternalServerError || !strings.Contains(response.Body.String(), "retry the request") || strings.Contains(response.Body.String(), "cursor") {
						t.Errorf("%s the agent's read of %s answers %d %s, want an error to retry, with no cursor", when, path, response.Code, response.Body)
					}
				}
			}
			recorded := func() (uses int) {
				t.Helper()
				if err := f.Database.Pool.QueryRow(t.Context(), `select count(*) from agent_sessions where id = $1 and 'alice' = any(used_without_list_by)`, agent).Scan(&uses); err != nil {
					t.Fatal(err)
				}
				return uses
			}

			apitest.SeedExec(t, f.Database, "refuse each write of a session's use", `alter table agent_sessions add constraint test_use_refused check (false) not valid`)
			reads("while its use can't be recorded", given.whole)
			if uses := recorded(); uses != 0 {
				t.Errorf("%d uses of the agent are recorded: each record was to fail", uses)
			}
			apitest.SeedExec(t, f.Database, "take the writes of a session's use again", `alter table agent_sessions drop constraint test_use_refused`)
			reads("once its use can be recorded", true)
			if uses := recorded(); uses != 1 {
				t.Errorf("%d uses of the agent are recorded, want one", uses)
			}
		})
	}
}

func TestAnAgentsAnswersWaitForTheRecordOfItsUse(t *testing.T) {
	t.Parallel()
	const agent = apitest.AnswersSession
	f, token := newPrivateAnswersFixture(t)
	message := f.Direct(t, agent, map[string]any{"body": "Please check the server.", "delivery": "btw"}, "alice")
	f.PublishOutbox(t)
	testserver.SafeHorizon(t, f.Served)
	hold, err := f.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = hold.Rollback(context.Background()) })
	if _, err := store.RecordSessionUse(t.Context(), hold, store.SessionUse{Session: agent}); err != nil {
		t.Fatalf("hold the first use of the agent: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/v1/agents/"+agent+"/answers", nil, token)
	}()
	testwait.Quiet(t, "the answers of an agent whose first use is held", answered, time.Second,
		"a first try that gives up after 200 ms leaves no lock or statement that tells it from the second one")
	if err := hold.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	response := testwait.Receive(t, "the agent's answers once its use can be recorded", answered)
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), message) {
		t.Errorf("the agent's read answers %d %s once its use can be recorded, want the message %s", response.Code, response.Body, message)
	}
	testserver.WantSessionUse(t, f.Database, agent, "", "", "alice")
}

func TestAnAgentRepliesToItsDirectMessageOnceItReadItsAnswers(t *testing.T) {
	t.Parallel()
	for version, replies := range map[string]string{"v1": "/reply", "v2": "/replies"} {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			f, token := newPrivateAnswersFixture(t)
			message := f.Direct(t, apitest.AnswersSession, map[string]any{"body": "Please check the server.", "delivery": "btw"}, "alice")
			reply := func() *httptest.ResponseRecorder {
				return apitest.AgentRequest(t, f.Handler, http.MethodPost, "/api/"+version+"/messages/"+message+replies,
					map[string]any{"actor": apitest.NamedSession(apitest.AnswersSession), "attempt": 1, "body": "The server runs."}, token)
			}
			apitest.RequireRefused(t, reply(), http.StatusNotFound, "MESSAGE_NOT_FOUND")
			apitest.WantStatus(t, "the agent's read of its answers",
				apitest.AgentRequest(t, f.Handler, http.MethodGet, "/api/"+version+"/agents/"+apitest.AnswersSession+"/answers", nil, token), http.StatusOK)
			apitest.WantStatus(t, "the agent's reply after the read", reply(), http.StatusCreated)
		})
	}
}

func TestAnAgentThatReadAPrivateProjectOnceStaysHiddenOnceItCameBack(t *testing.T) {
	t.Parallel()
	const (
		member, outsider = apitest.BrokerTestPerson, "outsider@example.com"
		agent, other     = "ses_a_read_once", "ses_b_public_only"
	)
	agents := []string{agent, other}
	var ended atomic.Bool
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: agentsListener(t, agents, other, &ended).URL})
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	apitest.SeedExec(t, rig.Database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	conversations := map[string]string{}
	for _, name := range agents {
		sent := apitest.PostAgentMessage(t, rig.Handler, name, map[string]any{"body": "A question.", "delivery": "btw"}, member)
		conversations[name] = apitest.DecodeBody[model.Message](t, apitest.WantStatus(t, "ask "+name, sent, http.StatusCreated)).ID
	}
	issues := map[string]string{
		apitest.BrokerTestProject:  rig.Issue(t, apitest.BrokerTestProject, "An issue of the public project", nil),
		apitest.PrivateTestProject: rig.Issue(t, apitest.PrivateTestProject, "An issue of the private project", nil),
	}
	rig.MakePrivate(t)
	read := func(name, project string) {
		t.Helper()
		answer := apitest.LiveNamedToken(rig.Caller.Jkt)
		answer.Session, answer.Person, answer.Projects = name, member, []string{project}
		token := "token-of-" + name + "-for-" + project
		rig.Broker.Says(token, answer)
		apitest.WantStatus(t, name+" reads an issue of "+project, rig.Send(t, token, http.MethodGet, "/api/v2/issues/"+issues[project], nil), http.StatusOK)
	}
	callers := map[string]func(path string) *httptest.ResponseRecorder{}
	for name, login := range map[string]string{"the member": member, "the outsider": outsider} {
		callers[name] = func(path string) *httptest.ResponseRecorder {
			return apitest.DispatchRequest(t, rig.Handler, http.MethodGet, path, nil, login)
		}
	}
	check := func(t *testing.T) {
		t.Helper()
		wantAgentsFound(t, callers, agents, conversations, ended.Load(), "the member", []string{other}, agents)
	}
	read(other, apitest.BrokerTestProject)
	read(agent, apitest.PrivateTestProject)
	t.Run("after its one read", check)
	ended.Store(true)
	testserver.ExpireStoredRoster(t, rig.Served)
	t.Run("once it ended", check)
	ended.Store(false)
	testserver.ExpireStoredRoster(t, rig.Served)
	read(agent, apitest.BrokerTestProject)
	t.Run("once it came back with a login of the public project", check)
}
