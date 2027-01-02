//go:build testhooks

package conversations_test

import (
	"encoding/json"
	"maps"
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
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestALimitedMemberReadsTheirOwnAgentsAndNothingOfAnyOther reads the lists of agents and the answers that an agent got, in each
// state of row security, and with a Prefer header as without one. A limited member gets the agent that signed in for them, by its id
// also each one that only their token named, whatever the listener lists and others wrote to it, and of each the answers in their
// project. An agent of a colleague, one that a colleague used too, and one of another limited member answer as an id that nobody has.
// An agent last acted at the time of its newest event that the reader may read: for the member the newest in their project, and none for
// an agent that acted outside it alone; for the colleague the newest of all; for the colleague's agent, which reads its own row with a
// login that lists one of its two projects, the newest in that one.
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

		elsewhere = "ses_j_signed_in_and_acts_elsewhere"

		stampedTitle = "A title of its own"
	)
	var ended atomic.Bool
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	agents := []string{own, named, colleagues, shared, elsewhere}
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
	const older, newer = "2100-01-01T00:00:00Z", "2100-01-02T00:00:00Z"
	for _, act := range []struct{ agent, project, at string }{
		{own, privateProject, older}, {own, publicProject, newer}, {elsewhere, publicProject, newer},
		{colleagues, publicProject, older}, {colleagues, privateProject, newer},
	} {
		at, err := time.Parse(time.RFC3339, act.at)
		if err != nil {
			t.Fatal(err)
		}
		apitest.InsertEventRow(t, rig.Database, issues[act.project], "comment.created", `{"kind":"session","id":"`+act.agent+`"}`, `{}`, at)
	}
	apitest.SeedExec(t, rig.Database, "sign three agents in", `insert into session_owners (session_id, login) values ($1, $3), ($2, $4), ($5, $3)`, own, colleagues, listed, colleague, elsewhere)
	apitest.SeedExec(t, rig.Database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	rig.MakePrivate(t)
	const tokenOfOwn, tokenOfColleagues = "token-of-the-listed-members-agent", "token-of-the-colleagues-agent"
	held := apitest.LiveNamedToken(rig.Caller.Jkt)
	held.Session, held.Person, held.Projects = own, listed, []string{privateProject}
	rig.Broker.Says(tokenOfOwn, held)
	held.Session, held.Person, held.Projects = colleagues, colleague, []string{publicProject}
	rig.Broker.Says(tokenOfColleagues, held)

	byID := func(route string) func(...string) string {
		return func(ids ...string) string { return route + "?id=" + strings.Join(ids, "&id=") }
	}
	lists := []func(ids ...string) string{
		byID("/api/v1/agents/states"), byID("/api/v2/agents/states"), byID("/api/v1/agents/known"), byID("/api/v2/known-sessions"),
	}
	answers := []func(ids ...string) string{
		func(ids ...string) string { return "/api/v1/agents/" + ids[0] + "/answers?since=" + since },
		func(ids ...string) string { return "/api/v2/agents/" + ids[0] + "/answers?from=" + since },
		func(ids ...string) string {
			return "/api/v1/agents/" + ids[0] + "/answers?max_chars=100000&since=" + since
		},
		func(ids ...string) string {
			return "/api/v2/agents/" + ids[0] + "/answers?max_chars=100000&from=" + since
		},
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
	wantActive := func(what, list string, want map[string]string) {
		t.Helper()
		var rows []struct {
			Agent string `json:"session_id"`
			At    string `json:"last_activity"`
		}
		if err := json.Unmarshal([]byte(list), &rows); err != nil {
			t.Fatalf("%s: %v: %s", what, err, list)
		}
		got := map[string]string{}
		for _, row := range rows {
			if _, asked := want[row.Agent]; asked {
				got[row.Agent] = row.At
			}
		}
		if !maps.Equal(got, want) {
			t.Errorf("%s: the agents last acted at %v, want %v", what, got, want)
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
		listOfColleague := get(colleague, "/api/v1/agents")
		wantOnly(when+"the colleague lists the agents", listOfColleague, all, agents...)
		wantActive(when+"the colleague lists the agents", listOfColleague, map[string]string{own: newer, elsewhere: newer, colleagues: newer})
		wantActive(when+"the colleague's agent lists the agents", rig.Send(t, tokenOfColleagues, http.MethodGet, "/api/v1/agents", nil).Body.String(),
			map[string]string{colleagues: older})
		for _, list := range lists {
			wantOnly(when+"the colleague asks at "+list(), get(colleague, list(all...)), all, agents...)
		}
		for _, list := range answers {
			wantOnly(when+"the colleague asks for the answers of an agent", get(colleague, list(own)), asks, ofOwn, byUnlisted)
		}
		if !state.Policies {
			return
		}
		listOfListed := get(listed, "/api/v1/agents")
		wantOnly(when+"a limited member lists the agents", listOfListed, every, own, elsewhere)
		wantActive(when+"a limited member lists the agents", listOfListed, map[string]string{own: older, elsewhere: ""})
		wantOnly(when+"a limited member without an agent lists the agents", get(unlisted, "/api/v1/agents"), every)
		for _, list := range lists {
			target := list(every...)
			want := []string{own, elsewhere}
			if strings.Contains(list(), "known") {
				want = append(want, named)
				want = append(want, used...)
				rows := []string{`{"session_id":"` + own + `","title":"` + own + `"}`, `{"session_id":"` + elsewhere + `","title":"` + elsewhere + `"}`,
					`{"session_id":"` + named + `","title":"` + stampedTitle + `"}`}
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

// TestALimitedMemberReadsOnTheAnswersOfTheirProjectAlone reads the answers that a limited member's agent got since a cursor. What a
// colleague wrote, edited, deleted and answered in the member's project is among them, and nothing of the other project, of which the
// colleague gets the same. A cursor that the member took as a full member is stale.
func TestALimitedMemberReadsOnTheAnswersOfTheirProjectAlone(t *testing.T) {
	t.Parallel()
	const (
		colleague, member = apitest.BrokerTestPerson, "carol@example.com"
		theirs, other     = apitest.PrivateTestProject, apitest.BrokerTestProject
		agent             = "ses_a_signed_in"
		answers           = "/api/v1/agents/" + agent + "/answers"
	)
	var ended atomic.Bool
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		EnvoyURL: agentsListener(t, []string{agent}, agent, &ended).URL,
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	testserver.SeedMember(t, rig.Database, rig.Deps, colleague, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, member, "full", "")
	token := apitest.MintPersonalToken(t, rig.Handler, member, "a machine", []string{}).Token
	write := func(method, path string, body map[string]any, status int) string {
		t.Helper()
		written := apitest.WantStatus(t, method+" "+path, apitest.DispatchRequest(t, rig.Handler, method, path, body, colleague), status)
		return apitest.DecodeBody[struct{ ID string }](t, written).ID
	}
	issues, messages, asks := map[string]string{}, map[string]string{}, map[string][]string{}
	for _, project := range []string{theirs, other} {
		issues[project] = rig.Issue(t, project, "An issue of "+project, nil)
		for range 2 {
			asked := apitest.AgentRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issues[project]+"/asks",
				map[string]any{"question": "Which quay?", "actor": map[string]any{"kind": "session", "id": agent}}, token)
			asks[project] = append(asks[project], apitest.DecodeBody[model.Ask](t, apitest.WantStatus(t, "the agent asks in "+project, asked, http.StatusCreated)).ID)
		}
		messages[project] = write(http.MethodPost, "/api/v1/issues/"+issues[project]+"/messages",
			map[string]any{"body": "Look at the quay.", "target": "session:" + agent, "delivery": "btw"}, http.StatusCreated)
		apitest.SeedExec(t, rig.Database, "the message reaches the agent", `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
			values ($1, 'session:' || $2, 2, 'btw', $2, 'sent')`, messages[project], agent)
	}
	apitest.SeedExec(t, rig.Database, "sign the agent in", `insert into session_owners (session_id, login) values ($1, $2)`, agent, member)
	apitest.SeedExec(t, rig.Database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	cursorOf := func(reader string) string {
		t.Helper()
		testserver.SafeHorizon(t, rig.Served)
		read := apitest.WantStatus(t, reader+" reads the answers", apitest.DispatchRequest(t, rig.Handler, http.MethodGet, answers, nil, reader), http.StatusOK)
		cursor := apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, read).Cursor
		if cursor == "" {
			t.Fatalf("%s's read gives no cursor: %s", reader, read.Body)
		}
		return answers + "?after=" + url.QueryEscape(cursor)
	}
	asFullMember := cursorOf(member)
	rig.MakePrivate(t)
	limit := func() { testserver.SeedMember(t, rig.Database, rig.Deps, member, "restricted", theirs) }
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		if !state.Policies {
			return
		}
		apitest.RequireRefused(t, apitest.DispatchRequest(t, rig.Handler, http.MethodGet, asFullMember, nil, member), http.StatusConflict, "ANSWERS_CURSOR_STALE")
		asked, edited, deleted := map[string]string{}, map[string]string{}, map[string]string{}
		comment := func(project string) string {
			t.Helper()
			return write(http.MethodPost, "/api/v1/issues/"+issues[project]+"/comments", map[string]any{"body": "Soon.", "ask_id": asked[project]}, http.StatusCreated)
		}
		for project := range issues {
			asked[project], asks[project] = asks[project][0], asks[project][1:]
			edited[project], deleted[project] = comment(project), comment(project)
		}
		readOn := map[string]string{colleague: cursorOf(colleague), member: cursorOf(member)}
		touched := map[string][]string{}
		for project := range issues {
			write(http.MethodPatch, "/api/v1/comments/"+edited[project], map[string]any{"body": "Tomorrow."}, http.StatusOK)
			write(http.MethodDelete, "/api/v1/comments/"+deleted[project], nil, http.StatusOK)
			write(http.MethodPatch, "/api/v1/messages/"+messages[project], map[string]any{"body": "Look at it while " + state.Name + "."}, http.StatusOK)
			touched[project] = []string{edited[project], deleted[project], messages[project], asked[project], comment(project)}
			write(http.MethodPost, "/api/v1/asks/"+asked[project]+"/answer", map[string]any{"selected": []string{}, "text": "The north one."}, http.StatusOK)
		}
		testserver.SafeHorizon(t, rig.Served)
		both := slices.Concat(touched[theirs], touched[other])
		for reader, want := range map[string][]string{colleague: both, member: touched[theirs]} {
			body := apitest.WantStatus(t, reader+" reads on", apitest.DispatchRequest(t, rig.Handler, http.MethodGet, readOn[reader], nil, reader), http.StatusOK).Body.String()
			for _, id := range both {
				if holds := strings.Contains(body, `"`+id+`"`); holds != slices.Contains(want, id) {
					t.Errorf("while %s, %s reads on: %s, holds %s: %t, want %q alone", state.Name, reader, body, id, holds, want)
				}
			}
		}
	})
}
