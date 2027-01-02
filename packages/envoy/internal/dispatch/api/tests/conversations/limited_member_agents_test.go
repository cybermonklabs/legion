//go:build testhooks

package conversations_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestALimitedMemberReadsTheirOwnAgentsAndNothingOfAnyOther reads the lists of agents and the answers that an agent got, in each
// state of row security, and with a Prefer header as without one. A limited member gets the agent that signed in for them, by its id
// also each one that only their token named, whatever the listener lists and others wrote to it, and of each the answers in their
// project. An agent of a colleague, one that a colleague used too, and one of another limited member answer as an id that nobody has.
func TestALimitedMemberReadsTheirOwnAgentsAndNothingOfAnyOther(t *testing.T) {
	t.Parallel()
	const (
		colleague, listed, unlisted   = apitest.BrokerTestPerson, "carol@example.com", "dave@example.com"
		publicProject, privateProject = apitest.BrokerTestProject, apitest.PrivateTestProject

		own        = "ses_a_signed_in"
		named      = "ses_b_named_by_a_token"
		colleagues = "ses_c_of_a_colleague"
		shared     = "ses_d_used_by_both"
		unknown    = "ses_e_unknown"

		usedAndListed = "ses_f_used_and_listed"
		usedAlone     = "ses_g_used_alone"
		usedToRead    = "ses_h_used_to_read"
		usedAndSentTo = "ses_i_used_and_sent_to"

		stampedTitle = "A title of its own"
	)
	var ended atomic.Bool
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	agents := []string{own, named, colleagues, shared}
	used := []string{usedAndListed, usedAlone, usedToRead, usedAndSentTo}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		EnvoyURL: agentsListener(t, append([]string{usedAndListed}, agents...), own, &ended).URL,
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	tokens := map[string]string{}
	for _, person := range []string{colleague, listed, unlisted} {
		testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "")
		tokens[person] = apitest.MintPersonalToken(t, rig.Handler, person, "a machine", []string{}).Token
	}
	issues := map[string]string{}
	for _, project := range []string{publicProject, privateProject} {
		issues[project] = rig.Issue(t, project, "An issue of "+project, nil)
	}
	answered := func(person, agent, project, by string) string {
		t.Helper()
		asked := apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issues[project]+"/asks", map[string]any{
			"question": "Which quay?",
			"actor":    map[string]any{"kind": "session", "id": agent, "origin": map[string]any{"session_title": stampedTitle}},
		}, tokens[person])
		ask := apitest.DecodeBody[model.Ask](t, apitest.WantStatus(t, agent+" asks in "+project, asked, http.StatusCreated)).ID
		answer := apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/asks/"+ask+"/answer",
			map[string]any{"selected": []string{}, "text": "The north one."}, by)
		apitest.WantStatus(t, by+" answers "+agent, answer, http.StatusOK)
		return ask
	}
	ofOwn, ofNamed := answered(listed, own, privateProject, colleague), answered(listed, named, privateProject, colleague)
	byUnlisted := answered(listed, own, publicProject, unlisted)
	asks := []string{ofOwn, ofNamed, byUnlisted, answered(colleague, colleagues, privateProject, colleague),
		answered(listed, shared, privateProject, colleague), answered(colleague, shared, privateProject, colleague)}
	for _, agent := range []string{usedAndListed, usedAlone, usedAndSentTo} {
		comment := apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+privateProject+"-999/comments",
			map[string]any{"body": "Soon.", "actor": map[string]any{"kind": "session", "id": agent}}, tokens[listed])
		apitest.WantStatus(t, agent+" comments on an issue that nobody has", comment, http.StatusNotFound)
	}
	since := url.QueryEscape(time.Now().UTC().Add(-time.Hour).Format(time.RFC3339))
	read := apitest.AgentRequest(t, rig.Handler, http.MethodGet, "/api/v1/agents/"+usedToRead+"/answers?since="+since, nil, tokens[listed])
	apitest.WantStatus(t, "the member's token reads the answers of "+usedToRead, read, http.StatusOK)
	apitest.SeedExec(t, rig.Database, "the colleague writes to an agent that does not run",
		`insert into comments (direct_session_id, author, body) values ($1, jsonb_build_object('kind', 'user', 'id', $2::text), 'Soon.')`, usedAndSentTo, colleague)
	apitest.SeedExec(t, rig.Database, "sign two agents in", `insert into session_owners (session_id, login) values ($1, $3), ($2, $4)`, own, colleagues, listed, colleague)
	apitest.SeedExec(t, rig.Database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	rig.MakePrivate(t)
	const tokenOfOwn = "token-of-the-listed-members-agent"
	held := apitest.LiveNamedToken(rig.Caller.Jkt)
	held.Session, held.Person, held.Projects = own, listed, []string{privateProject}
	rig.Broker.Says(tokenOfOwn, held)

	byID := func(route string) func(...string) string {
		return func(ids ...string) string { return route + "?id=" + strings.Join(ids, "&id=") }
	}
	lists := []func(ids ...string) string{
		byID("/api/v1/agents/states"), byID("/api/v2/agents/states"), byID("/api/v1/agents/known"), byID("/api/v2/known-sessions"),
	}
	answers := []func(ids ...string) string{
		func(ids ...string) string { return "/api/v1/agents/" + ids[0] + "/answers?since=" + since },
		func(ids ...string) string { return "/api/v2/agents/" + ids[0] + "/answers?from=" + since },
	}
	get := func(login, target string) string {
		t.Helper()
		plain := apitest.WantStatus(t, login+" reads "+target, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, login), http.StatusOK)
		request, waits := apitest.NewDispatchRequest(t, http.MethodGet, target, nil, login), httptest.NewRecorder()
		request.Header.Set("Prefer", "wait=1")
		rig.Handler.ServeHTTP(waits, request)
		if waits.Code != plain.Code || waits.Body.String() != plain.Body.String() {
			t.Errorf("%s reads %s with a Prefer header: %d %s, want %s", login, target, waits.Code, waits.Body, plain.Body)
		}
		return plain.Body.String()
	}
	wantOnly := func(what, body string, among []string, want ...string) {
		t.Helper()
		for _, id := range among {
			if holds := strings.Contains(body, `"`+id+`"`); holds != slices.Contains(want, id) {
				t.Errorf("%s: %s, holds %s: %t, want %q alone", what, body, id, holds, want)
			}
		}
	}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, listed, "restricted", privateProject)
		testserver.SeedMember(t, rig.Database, rig.Deps, unlisted, "restricted", publicProject)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		when := "while " + state.Name + ", "
		all := append([]string{unknown}, agents...)
		every := slices.Concat(all, used)
		wantOnly(when+"the colleague lists the agents", get(colleague, "/api/v1/agents"), all, agents...)
		for _, list := range lists {
			wantOnly(when+"the colleague asks at "+list(), get(colleague, list(all...)), all, agents...)
		}
		for _, list := range answers {
			wantOnly(when+"the colleague asks for the answers of an agent", get(colleague, list(own)), asks, ofOwn, byUnlisted)
		}
		if !state.Policies {
			return
		}
		wantOnly(when+"a limited member lists the agents", get(listed, "/api/v1/agents"), every, own)
		wantOnly(when+"a limited member without an agent lists the agents", get(unlisted, "/api/v1/agents"), every)
		for _, list := range lists {
			target := list(every...)
			want := []string{own}
			if strings.Contains(list(), "known") {
				want = append(want, named)
				want = append(want, used...)
				rows := []string{`{"session_id":"` + own + `","title":"` + own + `"}`, `{"session_id":"` + named + `","title":"` + stampedTitle + `"}`}
				for _, agent := range used {
					rows = append(rows, `{"session_id":"`+agent+`","title":null}`)
				}
				body := get(listed, target)
				for _, row := range rows {
					if !strings.Contains(body, row) {
						t.Errorf("%sa limited member reads %s: %s, want %s in it", when, target, body, row)
					}
				}
			}
			wantOnly(when+"a limited member asks at "+list(), get(listed, target), every, want...)
			wantOnly(when+"a limited member without an agent asks at "+list(), get(unlisted, target), every)
		}
		for _, list := range answers {
			wantOnly(when+"a limited member asks for the answers of their agent", get(listed, list(own)), asks, ofOwn)
			wantOnly(when+"a limited member asks for the answers of the agent that their token named", get(listed, list(named)), asks, ofNamed)
			wantOnly(when+"the limited member's agent asks for its answers", rig.Send(t, tokenOfOwn, http.MethodGet, list(own), nil).Body.String(), asks, ofOwn)
		}
		for _, one := range slices.Concat(lists, answers) {
			for reader, others := range map[string][]string{listed: {colleagues, shared}, unlisted: slices.Concat(agents, used)} {
				nobody := get(reader, one(unknown))
				for _, other := range others {
					if body := strings.ReplaceAll(get(reader, one(other)), other, unknown); body != nobody {
						t.Errorf("%s%s reads %s: %s, want what an id that nobody has answers, %s", when, reader, one(other), body, nobody)
					}
				}
			}
		}
	})
}
