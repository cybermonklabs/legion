//go:build testhooks

package going_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	privateWords = "The vault's harbour chart is due on Friday."
	planWords    = "Open chart, renamed by the run"
)

type goingCaller struct {
	name    string
	request func(t *testing.T, method, path string, body any) *http.Request
}

func (c goingCaller) send(t *testing.T, handler http.Handler, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	request := c.request(t, method, path, body)
	if body == nil {
		request.Body = http.NoBody
	}
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	return response
}

// goingWorld is one full member of a private project with everybody who acts for them: they themselves at the
// sign-in, three personal tokens and three agents, whose tokens list the private project, the public one and none.
type goingWorld struct {
	rig                    *testserver.PrivateProjectRig
	member, outsider       goingCaller
	hidden, open, unlisted goingCaller
	agents                 []goingCaller
	hiddenIssue, openIssue string
	client                 agentwire.Client
	missing                map[string]missingAnswer
}

type missingAnswer struct {
	id, body string
	status   int
}

func atSignIn(name, login string) goingCaller {
	return goingCaller{name, func(t *testing.T, method, path string, body any) *http.Request {
		t.Helper()
		return apitest.NewDispatchRequest(t, method, path, body, login)
	}}
}

func newGoingWorld(t *testing.T, options testserver.TestServerOptions) goingWorld {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, options)
	w := goingWorld{rig: rig, member: atSignIn("the member at the sign-in", apitest.ListedPerson), outsider: atSignIn("an outsider", apitest.UnlistedPerson),
		missing: map[string]missingAnswer{}}
	w.hiddenIssue = rig.Issue(t, apitest.PrivateTestProject, "An issue of the private project", nil)
	w.openIssue = rig.Issue(t, apitest.BrokerTestProject, "Open chart", nil)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.ListedPerson, "full", apitest.PrivateTestProject)
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.UnlistedPerson, "full", "")
	lists := []struct {
		name     string
		projects []string
	}{{"the private project", []string{apitest.PrivateTestProject}}, {"the public project", []string{apitest.BrokerTestProject}}, {"no project", nil}}
	for at, token := range []*goingCaller{&w.hidden, &w.open, &w.unlisted} {
		*token = w.mintToken(t, w.member, "the personal token that lists "+lists[at].name, lists[at].projects...)
	}
	for _, list := range lists {
		agent, _ := w.agentThatCanLoseProjects(t, "the agent whose token lists "+list.name, list.projects)
		w.agents = append(w.agents, agent)
	}
	listener, err := api.ServerListenAgentAtItsDirectoryForTest(rig.Served, "")
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	w.client = agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	return w
}

func (w goingWorld) agentThatCanLoseProjects(t *testing.T, name string, projects []string) (agent goingCaller, lose func(left ...string)) {
	t.Helper()
	caller, token := testserver.NewBrokerCaller(t), "token-"+uuid.NewString()
	says := apitest.LiveNamedToken(caller.Jkt)
	says.Person, says.Session = apitest.ListedPerson, "ses-"+uuid.NewString()
	says.ProjectScope, says.Projects = ciphertoken.ProjectScopePerson, projects
	w.rig.Broker.Says(token, says)
	agent = goingCaller{name, func(t *testing.T, method, path string, body any) *http.Request {
		t.Helper()
		return caller.Presenting(t, method, path, token, body)
	}}
	return agent, func(left ...string) {
		notYetAsked := "token-" + uuid.NewString()
		token = notYetAsked
		says.Projects, says.IssuedProjects = append([]string{}, left...), projects
		w.rig.Broker.Says(token, says)
	}
}

func (w goingWorld) mintToken(t *testing.T, person goingCaller, name string, projects ...string) goingCaller {
	t.Helper()
	minted := person.send(t, w.rig.Handler, http.MethodPost, "/api/v1/me/agent-tokens",
		map[string]any{"name": name, "scopes": []string{model.ScopePerson}, "projects": projects})
	apitest.RequireTaken(t, "mint "+name, minted, http.StatusCreated)
	plaintext := apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
	return goingCaller{name, func(t *testing.T, method, path string, body any) *http.Request {
		t.Helper()
		request := apitest.NewDispatchRequest(t, method, path, body, "")
		request.Header.Set("Authorization", "Bearer "+plaintext)
		return request
	}}
}

func (w goingWorld) daemonOf(t *testing.T, name, person, project string) goingCaller {
	t.Helper()
	caller, token := testserver.NewBrokerCaller(t), "token-"+uuid.NewString()
	says := testserver.LiveDaemonTokenOf(caller.Jkt, project)
	says.Person = person
	w.rig.Broker.Says(token, says)
	return goingCaller{name, func(t *testing.T, method, path string, body any) *http.Request {
		t.Helper()
		return caller.Presenting(t, method, path, token, body)
	}}
}

func (w goingWorld) tokens() []goingCaller { return []goingCaller{w.hidden, w.open, w.unlisted} }

func (w goingWorld) ofTheMember() []goingCaller {
	return slices.Concat([]goingCaller{w.member}, w.tokens(), w.agents)
}

func (w goingWorld) takeTheMemberOff(t *testing.T) {
	t.Helper()
	apitest.AccessWrite(t, w.rig.Database, "take the member off the project", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, w.rig.Deps.Events, apitest.PrivateTestProject, access.PrincipalPerson, apitest.ListedPerson,
			model.Actor{Kind: "user", ID: apitest.BrokerTestPerson})
		return err
	})
}

func (w goingWorld) count(t *testing.T, query string, args ...any) (rows int) {
	t.Helper()
	if err := w.rig.Database.Pool.QueryRow(t.Context(), query, args...).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func runInput(about map[string]string, continues string) map[string]any {
	input := map[string]any{"words": "What is due?"}
	if about != nil {
		input["context"] = about
	}
	if continues != "" {
		input["continues"] = continues
	}
	return input
}

func (w goingWorld) start(t *testing.T, asker goingCaller, about map[string]string, continues string) string {
	t.Helper()
	started := asker.send(t, w.rig.Handler, http.MethodPost, apitest.CommandBarRuns, runInput(about, continues))
	apitest.RequireTaken(t, asker.name+" starts a run", started, http.StatusCreated)
	return apitest.DecodeBody[struct{ ID string }](t, started).ID
}

// answer has a run say the private project's words and propose a plan on an issue of the public one, as its worker does,
// and answers the lease its worker holds.
func (w goingWorld) answer(t *testing.T, run string) string {
	t.Helper()
	claim, err := w.client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "asker"})
	if err != nil || claim.Run == nil || claim.Run.ID != run {
		t.Fatalf("claim run %s: %+v, %v", run, claim.Run, err)
	}
	if _, err := goingrun.Append(t.Context(), w.rig.Database.Pool, run, claim.Run.LeaseToken,
		[]goingrun.Frame{{Name: "reply", Data: []byte(`{"text":"` + privateWords + `"}`)}}); err != nil {
		t.Fatalf("store the reply of run %s: %v", run, err)
	}
	proposed, err := w.client.Call(t.Context(), agentwire.CallRequest{Run: run, LeaseToken: claim.Run.LeaseToken, Step: 1, Call: 1, Kind: agentwire.KindPlan,
		Proposal: &agentwire.PlanProposal{Summary: planWords, Changes: []agentwire.PlanChange{apitest.E4Rename(t, w.openIssue, planWords)}}})
	if err != nil || proposed.Status != http.StatusOK {
		t.Fatalf("propose the plan of run %s: %d %s, %v", run, proposed.Status, proposed.Body, err)
	}
	return claim.Run.LeaseToken
}

func (w goingWorld) stop(t *testing.T, run string) {
	t.Helper()
	apitest.RequireTaken(t, "stop run "+run, w.member.send(t, w.rig.Handler, http.MethodPut, runPath(run)+"/state", stopRun), http.StatusOK)
}

var stopRun = map[string]string{"state": "stopped"}

func runPath(run string) string { return apitest.CommandBarRuns + "/" + run }

// requireAsMissing holds the answer of ask about a row to what the same caller's same request answers about an id that
// nobody holds, which it asks once.
func (w goingWorld) requireAsMissing(t *testing.T, caller goingCaller, request, of, id, code string, ask func(id string) *httptest.ResponseRecorder) {
	t.Helper()
	want, asked := w.missing[caller.name+request]
	if !asked {
		want.id = uuid.NewString()
		answer := ask(want.id)
		want.status, want.body = answer.Code, answer.Body.String()
		w.missing[caller.name+request] = want
	}
	if want.status != http.StatusNotFound || !strings.Contains(want.body, code) {
		t.Fatalf("%s asks %s of a missing one: %d %s, want 404 %s", caller.name, request, want.status, want.body, code)
	}
	if got := ask(id); got.Code != want.status || strings.ReplaceAll(got.Body.String(), id, want.id) != want.body {
		t.Errorf("%s asks %s of %s: %d %s, want the answer of a missing one: %d %s", caller.name, request, of, got.Code, got.Body, want.status, want.body)
	}
}

func requireSaying(t *testing.T, what, words string, answer *httptest.ResponseRecorder) {
	t.Helper()
	if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), words) {
		t.Errorf("%s: %d %s, want 200 with %q", what, answer.Code, answer.Body, words)
	}
}

func TestARunGoesToItsPersonAndToTheTokenThatAskedIt(t *testing.T) {
	t.Parallel()
	w := newGoingWorld(t, testserver.TestServerOptions{})
	handler := w.rig.Handler
	inPublic, inHidden := map[string]string{"project": apitest.BrokerTestProject}, map[string]string{"project": apitest.PrivateTestProject}
	reads := []struct{ path, says string }{{"", planWords}, {"/plan", planWords}}

	t.Run("while every project is public", func(t *testing.T) {
		run := w.start(t, w.member, inHidden, "")
		w.answer(t, run)
		for _, reader := range w.ofTheMember() {
			for _, read := range reads {
				requireSaying(t, reader.name+" reads "+read.path, read.says, reader.send(t, handler, http.MethodGet, runPath(run)+read.path, nil))
			}
		}
		for _, reader := range slices.Backward(w.ofTheMember()) {
			requireSaying(t, reader.name+" stops it", `"stopped"`, reader.send(t, handler, http.MethodPut, runPath(run)+"/state", stopRun))
			requireSaying(t, reader.name+" reads its events", privateWords, reader.send(t, handler, http.MethodGet, runPath(run)+"/events", nil))
		}
		w.stop(t, w.start(t, w.open, nil, run))
	})
	early := w.start(t, w.open, inHidden, "")
	w.answer(t, early)
	w.rig.MakePrivate(t)

	for _, asked := range []struct {
		name    string
		asker   goingCaller
		about   map[string]string
		readers []goingCaller
		unnamed bool
		run     string
	}{
		{name: "with the public project's token, in the private project while it was public", asker: w.open, readers: []goingCaller{w.member}, run: early},
		{name: "at the sign-in, about no project", asker: w.member, readers: []goingCaller{w.member}},
		{name: "at the sign-in, in the public project", asker: w.member, about: inPublic, readers: []goingCaller{w.member}},
		{name: "at the sign-in, in the private project", asker: w.member, about: inHidden, readers: []goingCaller{w.member}},
		{name: "at the sign-in, about an issue of the private project", asker: w.member, about: map[string]string{"issue": w.hiddenIssue}, readers: []goingCaller{w.member}},
		{name: "with the private project's token, about no project", asker: w.hidden, readers: []goingCaller{w.member, w.hidden}},
		{name: "with the private project's token, in it", asker: w.hidden, about: inHidden, readers: []goingCaller{w.member, w.hidden}},
		{name: "with the public project's token, in it", asker: w.open, about: inPublic, readers: []goingCaller{w.member, w.open}},
		{name: "with a token that lists none, about no project", asker: w.unlisted, readers: []goingCaller{w.member, w.unlisted}},
		{name: "with the public project's token, in the private project", asker: w.open, about: inHidden, readers: []goingCaller{w.member, w.open}},
		{name: "with a token that the run doesn't name", asker: w.hidden, readers: []goingCaller{w.member}, unnamed: true},
	} {
		t.Run(asked.name, func(t *testing.T) {
			run := asked.run
			if run == "" {
				run = w.start(t, asked.asker, asked.about, "")
				w.answer(t, run)
			}
			if asked.unnamed {
				apitest.SeedExec(t, w.rig.Database, "the run's row names no token", `update going_runs set asked_by = null where id = $1::uuid`, run)
			}
			mayRead := func(caller goingCaller) bool {
				return slices.ContainsFunc(asked.readers, func(reader goingCaller) bool { return reader.name == caller.name })
			}
			callers := append(w.ofTheMember(), w.outsider)
			refuse := func(method, path string, body any) {
				t.Helper()
				for _, caller := range callers {
					if !mayRead(caller) {
						w.requireAsMissing(t, caller, method+" "+path, "the run", run, "GOING_RUN_NOT_FOUND", func(id string) *httptest.ResponseRecorder {
							return caller.send(t, handler, method, runPath(id)+path, body)
						})
					}
				}
			}
			for _, read := range reads {
				refuse(http.MethodGet, read.path, nil)
				for _, reader := range asked.readers {
					requireSaying(t, reader.name+" reads "+read.path, read.says, reader.send(t, handler, http.MethodGet, runPath(run)+read.path, nil))
				}
			}
			refuse(http.MethodPut, "/state", stopRun)
			if working := w.count(t, `select count(*) from going_runs where id = $1::uuid and state = 'working'`, run); working != 1 {
				t.Errorf("a stop by somebody who may not read the run ended it")
			}
			for _, reader := range slices.Backward(asked.readers) {
				requireSaying(t, reader.name+" stops it", `"stopped"`, reader.send(t, handler, http.MethodPut, runPath(run)+"/state", stopRun))
			}
			refuse(http.MethodGet, "/events", nil)
			for _, reader := range asked.readers {
				requireSaying(t, reader.name+" reads its events", privateWords, reader.send(t, handler, http.MethodGet, runPath(run)+"/events", nil))
			}

			stored := w.count(t, `select count(*) from going_runs`)
			for _, caller := range append(w.tokens(), w.outsider) {
				if !mayRead(caller) {
					w.requireAsMissing(t, caller, "continues", "the run", run, "GOING_RUN_NOT_FOUND", func(id string) *httptest.ResponseRecorder {
						return caller.send(t, handler, http.MethodPost, apitest.CommandBarRuns, runInput(nil, id))
					})
				}
			}
			if after := w.count(t, `select count(*) from going_runs`); after != stored {
				t.Errorf("%d runs began for callers who may not read the one before", after-stored)
			}
			for _, reader := range slices.Backward(asked.readers) {
				run = w.start(t, reader, nil, run)
				w.stop(t, run)
			}
		})
	}
}

func TestAPlaceItsAskerMayNotReadIsGivenAsOneThatIsNotThere(t *testing.T) {
	t.Parallel()
	w := newGoingWorld(t, testserver.TestServerOptions{})
	w.rig.MakePrivate(t)
	places := map[string]map[string]string{
		"a place of the private project": {"project": apitest.PrivateTestProject, "issue": w.hiddenIssue, "path": "/issues/" + w.hiddenIssue},
		"a place that is not there":      {"project": "NOWHERE", "issue": "NOWHERE-1", "path": "/issues/NOWHERE-1"},
	}
	answers, stored := map[string]map[string]any{}, map[string]string{}
	for name, about := range places {
		started := w.open.send(t, w.rig.Handler, http.MethodPost, apitest.CommandBarRuns, runInput(about, ""))
		apitest.RequireTaken(t, "the public project's token starts a run on "+name, started, http.StatusCreated)
		answer := apitest.DecodeBody[map[string]any](t, started)
		run, _ := answer["id"].(string)
		for _, varies := range []string{"id", "conversation", "created_at", "first_step_at", "first_text_at", "finished_at", "used"} {
			delete(answer, varies)
		}
		answers[name] = answer
		var place string
		if err := w.rig.Database.Pool.QueryRow(t.Context(), `select coalesce(context::text, '') from going_runs where id = $1::uuid`, run).Scan(&place); err != nil {
			t.Fatal(err)
		}
		stored[name] = place
		requireSaying(t, "the token that asked it reads the run on "+name, `"words"`, w.open.send(t, w.rig.Handler, http.MethodGet, runPath(run), nil))
		w.stop(t, run)
	}
	hidden, missing := "a place of the private project", "a place that is not there"
	if !apitest.JsonEqual(t, apitest.CommandJSON(t, answers[hidden]), string(apitest.CommandJSON(t, answers[missing]))) {
		t.Errorf("the run on %s answers %v, and the run on %s %v, want the same answer", hidden, answers[hidden], missing, answers[missing])
	}
	if stored[hidden] != stored[missing] || strings.Contains(stored[hidden], apitest.PrivateTestProject) {
		t.Errorf("the run on %s keeps the place %q, and the run on %s %q, want the same and no private project", hidden, stored[hidden], missing, stored[missing])
	}

	run := w.start(t, w.member, map[string]string{"project": apitest.PrivateTestProject}, "")
	requireSaying(t, "control: the member reads the run asked in the private project", `"words"`, w.member.send(t, w.rig.Handler, http.MethodGet, runPath(run), nil))
	w.takeTheMemberOff(t)
	w.requireAsMissing(t, w.member, "GET ", "the run whose place its person lost after it started", run, "GOING_RUN_NOT_FOUND", func(id string) *httptest.ResponseRecorder {
		return w.member.send(t, w.rig.Handler, http.MethodGet, runPath(id), nil)
	})
}

func (w goingWorld) keyed(t *testing.T, caller goingCaller, method, path, key string, body any) *httptest.ResponseRecorder {
	t.Helper()
	request := caller.request(t, method, path, body)
	if body == nil {
		request.Body = http.NoBody
	}
	request.Header.Set(contracts.IdempotencyKeyHeader, key)
	response := httptest.NewRecorder()
	w.rig.Handler.ServeHTTP(response, request)
	return response
}

func TestAKeyedRepeatGivesARunToNoOtherToken(t *testing.T) {
	t.Parallel()
	w := newGoingWorld(t, testserver.TestServerOptions{})
	w.rig.MakePrivate(t)
	startKey, stopKey := uuid.NewString(), uuid.NewString()
	started := w.keyed(t, w.hidden, http.MethodPost, apitest.CommandBarRuns, startKey, runInput(nil, ""))
	apitest.RequireTaken(t, "start a run", started, http.StatusCreated)
	run := apitest.DecodeBody[struct{ ID string }](t, started).ID
	w.answer(t, run)
	stopped := w.keyed(t, w.hidden, http.MethodPut, runPath(run)+"/state", stopKey, stopRun)
	requireSaying(t, "the token that asked stops the run", planWords, stopped)
	for _, repeat := range []struct {
		method, path, key string
		body              any
		first             *httptest.ResponseRecorder
		refused           string
	}{
		{http.MethodPost, apitest.CommandBarRuns, startKey, runInput(nil, ""), started, "ANSWER_NOT_KEPT"},
		{http.MethodPut, runPath(run) + "/state", stopKey, stopRun, stopped, "GOING_RUN_NOT_FOUND"},
	} {
		if again := w.keyed(t, w.hidden, repeat.method, repeat.path, repeat.key, repeat.body); again.Code != repeat.first.Code || !apitest.Replayed(again) {
			t.Errorf("the token that asked repeats %s: %d (replayed %t) %s, want %d again", repeat.method, again.Code, apitest.Replayed(again), again.Body, repeat.first.Code)
		}
		for _, another := range []goingCaller{w.open, w.unlisted} {
			again := w.keyed(t, another, repeat.method, repeat.path, repeat.key, repeat.body)
			if body := again.Body.String(); !strings.Contains(body, repeat.refused) || strings.Contains(body, run) || strings.Contains(body, planWords) || strings.Contains(body, `"words"`) {
				t.Errorf("%s repeats %s of another token: %d %s, want %s without the run", another.name, repeat.method, again.Code, again.Body, repeat.refused)
			}
		}
	}
}

func TestARepeatedStartGivesNoRunThatItsCallerNoLongerSees(t *testing.T) {
	t.Parallel()
	w := newGoingWorld(t, testserver.TestServerOptions{})
	starts := []struct {
		name     string
		asker    goingCaller
		about    map[string]string
		hidden   bool
		key, run string
		first    *httptest.ResponseRecorder
	}{
		{name: "at the sign-in, in the private project", asker: w.member, about: map[string]string{"project": apitest.PrivateTestProject}, hidden: true},
		{name: "with a token, in the private project", asker: w.hidden, about: map[string]string{"project": apitest.PrivateTestProject}, hidden: true},
		{name: "with a token, about an issue of the private project", asker: w.hidden, about: map[string]string{"issue": w.hiddenIssue}, hidden: true},
		{name: "with a token that lists only the public project, in the private one", asker: w.open, about: map[string]string{"project": apitest.PrivateTestProject}, hidden: true},
		{name: "with a token, in the public project", asker: w.hidden, about: map[string]string{"project": apitest.BrokerTestProject}},
		{name: "with a token that lists only the public project, about no project", asker: w.open},
		{name: "with a token, about no project", asker: w.hidden},
	}
	for at := range starts {
		start := &starts[at]
		start.key = uuid.NewString()
		start.first = w.keyed(t, start.asker, http.MethodPost, apitest.CommandBarRuns, start.key, runInput(start.about, ""))
		apitest.RequireTaken(t, "start a run "+start.name, start.first, http.StatusCreated)
		start.run = apitest.DecodeBody[struct{ ID string }](t, start.first).ID
	}
	refusedKey, blank := uuid.NewString(), map[string]any{"words": " "}
	refused := w.keyed(t, w.hidden, http.MethodPost, apitest.CommandBarRuns, refusedKey, blank)
	if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), "GOING_INPUT") {
		t.Fatalf("a start without words: %d %s, want 400 GOING_INPUT", refused.Code, refused.Body)
	}
	stored := w.count(t, `select count(*) from going_runs`)
	owns := func(caller goingCaller, at int) bool {
		return caller.name == w.member.name || caller.name == starts[at].asker.name
	}
	repeats := func(when string, callers []goingCaller, keeps func(caller goingCaller, at int) bool) {
		t.Helper()
		for at, start := range starts {
			for _, caller := range callers {
				what := when + ", " + caller.name + " repeats a start " + start.name
				again := w.keyed(t, caller, http.MethodPost, apitest.CommandBarRuns, start.key, runInput(start.about, ""))
				switch {
				case keeps(caller, at):
					if again.Code != http.StatusCreated || !apitest.Replayed(again) || again.Body.String() != start.first.Body.String() {
						t.Errorf("%s: %d (replayed %t) %s, want the kept answer %s", what, again.Code, apitest.Replayed(again), again.Body, start.first.Body)
					}
				case owns(caller, at):
					read := caller.send(t, w.rig.Handler, http.MethodGet, runPath(start.run), nil)
					if again.Code != http.StatusNotFound || !apitest.Replayed(again) || again.Body.String() != read.Body.String() || !strings.Contains(read.Body.String(), "GOING_RUN_NOT_FOUND") {
						t.Errorf("%s: %d (replayed %t) %s, want what a read of the run answers: %d %s", what, again.Code, apitest.Replayed(again), again.Body, read.Code, read.Body)
					}
				case strings.Contains(again.Body.String(), start.run) || strings.Contains(again.Body.String(), `"words"`):
					t.Errorf("%s: %d %s, want nothing of the run", what, again.Code, again.Body)
				}
			}
		}
	}
	repeats("while every project is public", append(w.tokens(), w.member), func(goingCaller, int) bool { return true })
	w.rig.MakePrivate(t)
	repeats("once a project is private", w.ofTheMember(), func(caller goingCaller, at int) bool {
		return owns(caller, at) && !(starts[at].hidden && caller.name == w.open.name)
	})
	w.takeTheMemberOff(t)
	repeats("once the member left the project", w.ofTheMember(), func(caller goingCaller, at int) bool {
		return owns(caller, at) && !starts[at].hidden && caller.name != w.hidden.name
	})

	if again := w.keyed(t, w.hidden, http.MethodPost, apitest.CommandBarRuns, refusedKey, blank); again.Code != refused.Code || !apitest.Replayed(again) || again.Body.String() != refused.Body.String() {
		t.Errorf("the token repeats its refused start: %d %s, want the kept refusal %s", again.Code, again.Body, refused.Body)
	}
	if again := w.keyed(t, w.open, http.MethodPost, apitest.CommandBarRuns, refusedKey, blank); !strings.Contains(again.Body.String(), contracts.IdempotencyAnswerNotKept) {
		t.Errorf("another token repeats a refused start: %d %s, want %s", again.Code, again.Body, contracts.IdempotencyAnswerNotKept)
	}
	if after := w.count(t, `select count(*) from going_runs`); after != stored {
		t.Errorf("%d runs began by a repeat", after-stored)
	}
	apitest.SeedExec(t, w.rig.Database, "no run can be read", `alter table going_runs rename to going_runs_elsewhere`)
	last := starts[len(starts)-1]
	if again := w.keyed(t, last.asker, http.MethodPost, apitest.CommandBarRuns, last.key, runInput(last.about, "")); again.Code < http.StatusInternalServerError || apitest.Replayed(again) {
		t.Errorf("a repeat whose run can't be read: %d (replayed %t) %s, want a failure that isn't said to be the kept answer", again.Code, apitest.Replayed(again), again.Body)
	}
}

// A run starts only at a person's sign-in or with their token, so the runs of an agent get its mark from a question that it
// asked.
func TestAnAgentReadsNoRunOnceItsPersonLeftAProjectOnItsList(t *testing.T) {
	t.Parallel()
	w := newGoingWorld(t, testserver.TestServerOptions{Answerer: &fakeAnswerer{frames: answerOfTheVault()}})
	w.rig.MakePrivate(t)
	type runAsker struct {
		goingCaller
		starts, loses bool
	}
	askers := []runAsker{{w.hidden, true, true}, {w.open, true, false}, {w.agents[0], false, true}, {w.agents[1], false, false}}
	type run struct {
		asker                  goingCaller
		id, what               string
		starts, loses, private bool
	}
	abouts := []struct {
		what    string
		about   map[string]string
		private bool
	}{
		{"no project", nil, false},
		{"the public project", map[string]string{"project": apitest.BrokerTestProject}, false},
		{"the private project", map[string]string{"project": apitest.PrivateTestProject}, true},
		{"an issue of the private project", map[string]string{"issue": w.hiddenIssue}, true},
	}
	begin := func(asker runAsker, about map[string]string) string {
		starter := asker.goingCaller
		if !asker.starts {
			starter = w.member
		}
		id := w.start(t, starter, about, "")
		w.answer(t, id)
		if !asker.starts {
			apitest.SeedExec(t, w.rig.Database, asker.name+" asked the run", `
				update going_runs set asked_by = (select asked_by from going_requests where id = $2::uuid) where id = $1::uuid`,
				id, w.ask(t, asker.goingCaller, ""))
		}
		return id
	}
	var runs, working []run
	for _, asker := range askers {
		for _, about := range abouts {
			if about.private && !asker.loses {
				continue // The list of this asker's token names no private project.
			}
			id := begin(asker, about.about)
			w.stop(t, id)
			runs = append(runs, run{asker.goingCaller, id, "the run about " + about.what + " of " + asker.name, asker.starts, asker.loses, about.private})
		}
	}
	// These begin last: a person has at most three runs at work at once, and these stay there.
	noProject, privateProject, token, agent := abouts[0], abouts[2], askers[0], askers[2]
	for _, asker := range []runAsker{token, agent} {
		working = append(working, run{asker: asker.goingCaller, id: begin(asker, noProject.about), what: "the working run about no project of " + asker.name})
	}
	working = append(working, run{asker: token.goingCaller, id: begin(token, privateProject.about), what: "the working run about the private project of " + token.name, private: true})
	reads := []struct {
		method, path string
		body         any
		says         string
	}{
		{http.MethodGet, "", nil, planWords},
		{http.MethodGet, "/plan", nil, planWords},
		{http.MethodGet, "/events", nil, privateWords},
		{http.MethodPut, "/state", stopRun, `"stopped"`},
	}
	walk := func(when string, left bool) {
		t.Helper()
		for _, run := range runs {
			for _, read := range reads {
				ask := func(caller goingCaller) func(id string) *httptest.ResponseRecorder {
					return func(id string) *httptest.ResponseRecorder {
						return caller.send(t, w.rig.Handler, read.method, runPath(id)+read.path, read.body)
					}
				}
				what := read.method + " " + read.path
				if left && run.loses {
					w.requireAsMissing(t, run.asker, what, run.what+" "+when, run.id, "GOING_RUN_NOT_FOUND", ask(run.asker))
				} else {
					requireSaying(t, when+", "+run.asker.name+" asks "+what+" of "+run.what, read.says, ask(run.asker)(run.id))
				}
				if left && run.private {
					w.requireAsMissing(t, w.member, what, run.what+" "+when, run.id, "GOING_RUN_NOT_FOUND", ask(w.member))
				} else {
					requireSaying(t, when+", the member asks "+what+" of "+run.what, read.says, ask(w.member)(run.id))
				}
			}
		}
	}
	walk("while their person is on the list", false)
	w.takeTheMemberOff(t)
	walk("once their person left", true)
	for _, run := range working {
		stop := func(id string) *httptest.ResponseRecorder {
			return run.asker.send(t, w.rig.Handler, http.MethodPut, runPath(id)+"/state", stopRun)
		}
		w.requireAsMissing(t, run.asker, "PUT /state", run.what, run.id, "GOING_RUN_NOT_FOUND", stop)
		if works := w.count(t, `select count(*) from going_runs where id = $1::uuid and state = 'working'`, run.id); works != 1 {
			t.Errorf("%s stopped %s, which it may not read", run.asker.name, run.what)
		}
		if !run.private {
			w.stop(t, run.id)
		}
	}
	for _, run := range runs {
		if !run.starts {
			continue
		}
		goesOn := func(id string) *httptest.ResponseRecorder {
			return run.asker.send(t, w.rig.Handler, http.MethodPost, apitest.CommandBarRuns, runInput(nil, id))
		}
		if !run.loses {
			apitest.RequireTaken(t, run.asker.name+" goes on with "+run.what, goesOn(run.id), http.StatusCreated)
			continue
		}
		stored := w.count(t, `select count(*) from going_runs`)
		w.requireAsMissing(t, run.asker, "continues", run.what, run.id, "GOING_RUN_NOT_FOUND", goesOn)
		if after := w.count(t, `select count(*) from going_runs`); after != stored {
			t.Errorf("%d runs began behind %s, which it may not read", after-stored, run.what)
		}
	}
}

func TestAConversationNamesTheProjectsOfItsEarlierRuns(t *testing.T) {
	t.Parallel()
	w := newGoingWorld(t, testserver.TestServerOptions{})
	handler := w.rig.Handler
	inPublic, inHidden := map[string]string{"project": apitest.BrokerTestProject}, map[string]string{"project": apitest.PrivateTestProject}
	type run struct {
		id, what       string
		hidden, newest bool
	}
	conversation := func(what string, turns ...map[string]string) (runs []run) {
		t.Helper()
		before, hidden := "", false
		for at, about := range turns {
			id := w.start(t, w.member, about, before)
			w.answer(t, id)
			w.stop(t, id)
			hidden = hidden || about["project"] == apitest.PrivateTestProject || about["issue"] == w.hiddenIssue
			runs, before = append(runs, run{id, fmt.Sprintf("%s, run %d", what, at+1), hidden, at+1 == len(turns)}), id
		}
		return runs
	}
	nobodys := conversation("a project that nobody made", map[string]string{"project": "NOWHERE"})
	w.rig.MakePrivate(t)
	runs := slices.Concat(nobodys,
		conversation("the private project, nothing, the public one", inHidden, nil, inPublic),
		conversation("the public project, an issue of the private one, nothing", inPublic, map[string]string{"issue": w.hiddenIssue}, nil),
		conversation("an issue of the private project in the public one", map[string]string{"project": apitest.BrokerTestProject, "issue": w.hiddenIssue}),
	)
	versions := map[string]string{}
	for _, run := range runs {
		plan := w.member.send(t, handler, http.MethodGet, runPath(run.id)+"/plan", nil)
		requireSaying(t, "the member reads the plan of "+run.what, planWords, plan)
		requireSaying(t, "the member reads the events of "+run.what, privateWords, w.member.send(t, handler, http.MethodGet, runPath(run.id)+"/events", nil))
		versions[run.id] = apitest.DecodeBody[goingplan.Plan](t, plan).Version
	}
	w.takeTheMemberOff(t)
	for _, run := range runs {
		review := map[string]any{"decision": "reject", "plan": 1, "version": versions[run.id]}
		routes := []struct {
			method, path string
			body         any
			says         string
		}{
			{http.MethodGet, "", nil, planWords},
			{http.MethodGet, "/plan", nil, planWords},
			{http.MethodGet, "/events", nil, privateWords},
			{http.MethodPut, "/state", stopRun, `"stopped"`},
			{http.MethodPut, "/reversal", nil, run.id},
		}
		for _, route := range routes {
			what := "who left the project asks " + route.method + " " + route.path + " of " + run.what
			ask := func(id string) *httptest.ResponseRecorder {
				return w.member.send(t, handler, route.method, runPath(id)+route.path, route.body)
			}
			if run.hidden {
				w.requireAsMissing(t, w.member, route.method+" "+route.path, run.what, run.id, "GOING_RUN_NOT_FOUND", ask)
			} else {
				requireSaying(t, what, route.says, ask(run.id))
			}
		}
		reviewed := func(id string) *httptest.ResponseRecorder {
			return w.member.send(t, handler, http.MethodPut, runPath(id)+"/plan-review", review)
		}
		goesOn := func(id string) *httptest.ResponseRecorder {
			return w.member.send(t, handler, http.MethodPost, apitest.CommandBarRuns, runInput(nil, id))
		}
		if run.hidden {
			w.requireAsMissing(t, w.member, "a review", run.what, run.id, "GOING_RUN_NOT_FOUND", reviewed)
			w.requireAsMissing(t, w.member, "continues", run.what, run.id, "GOING_RUN_NOT_FOUND", goesOn)
			continue
		}
		if answer := reviewed(run.id); !strings.Contains(answer.Body.String(), "GOING_PLAN_CHANGED") {
			t.Errorf("who left the project reviews %s, which has ended: %d %s, want GOING_PLAN_CHANGED", run.what, answer.Code, answer.Body)
		}
		if run.newest {
			apitest.RequireTaken(t, "who left the project goes on with "+run.what, goesOn(run.id), http.StatusCreated)
		}
	}
}

func TestAConversationShowsOnlyWhereItsNewestRunMayBeRead(t *testing.T) {
	t.Parallel()
	for _, lost := range []bool{false, true} {
		name := "while the asker keeps the private project"
		if lost {
			name = "once the asker lost the private project"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			w := newGoingWorld(t, testserver.TestServerOptions{})
			handler := w.rig.Handler
			w.rig.MakePrivate(t)
			first := w.start(t, w.hidden, map[string]string{"project": apitest.BrokerTestProject}, "")
			w.answer(t, first)
			w.stop(t, first)
			second := w.start(t, w.hidden, map[string]string{"project": apitest.PrivateTestProject}, first)
			lease := w.answer(t, second)
			if err := w.client.End(t.Context(), agentwire.EndRequest{Run: second, LeaseToken: lease, State: agentwire.StateWaiting}); err != nil {
				t.Fatalf("end the second turn on its plan: %v", err)
			}
			if lost {
				w.takeTheMemberOff(t)
			}
			for _, reader := range []struct {
				goingCaller
				sees bool
			}{{w.member, !lost}, {w.hidden, !lost}, {w.outsider, false}} {
				for _, list := range []string{"", "?state=waiting"} {
					res := reader.send(t, handler, http.MethodGet, "/api/v2/going-conversations"+list, nil)
					apitest.RequireTaken(t, reader.name+" lists the conversations"+list, res, http.StatusOK)
					listed := slices.ContainsFunc(apitest.DecodeBody[struct{ Items []struct{ ID string } }](t, res).Items,
						func(item struct{ ID string }) bool { return item.ID == first })
					if listed != reader.sees {
						t.Errorf("%s lists the conversation%s: %t, want %t", reader.name, list, listed, reader.sees)
					}
				}
				read := func(id string) *httptest.ResponseRecorder {
					return reader.send(t, handler, http.MethodGet, "/api/v2/going-conversations/"+id, nil)
				}
				if reader.sees {
					requireSaying(t, reader.name+" reads the conversation", second, read(first))
				} else {
					w.requireAsMissing(t, reader.goingCaller, "reads a conversation", "the conversation", first, "GOING_RUN_NOT_FOUND", read)
				}
				res := reader.send(t, handler, http.MethodGet, meInboxPath, nil)
				apitest.RequireTaken(t, reader.name+" reads the Inbox", res, http.StatusOK)
				inboxed := slices.ContainsFunc(apitest.DecodeBody[struct {
					Items []struct {
						Kind string
						Plan *struct{ Run string }
					}
				}](t, res).Items, func(item struct {
					Kind string
					Plan *struct{ Run string }
				}) bool {
					return item.Kind == "plan" && item.Plan != nil && item.Plan.Run == second
				})
				if inboxed != reader.sees {
					t.Errorf("%s finds the second turn's plan in the Inbox: %t, want %t", reader.name, inboxed, reader.sees)
				}
			}
		})
	}
}

func (w goingWorld) stream(t *testing.T, caller goingCaller, path string) (*apitest.GoingStreamSink, <-chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	testcleanup.Add(t, cancel)
	sink := &apitest.GoingStreamSink{HeaderField: http.Header{}, Flushed: make(chan struct{}, 1)}
	ended := make(chan struct{})
	request := caller.request(t, http.MethodGet, path, nil).WithContext(ctx)
	go func() {
		defer close(ended)
		w.rig.Handler.ServeHTTP(sink, request)
	}()
	return sink, ended
}

func TestAnOpenStreamOfARunEndsOnceItsReaderMayNotReadIt(t *testing.T) {
	t.Parallel()
	w := newGoingWorld(t, testserver.TestServerOptions{})
	for _, turn := range []struct {
		name         string
		asker, loser goingCaller
		hide         func(*testing.T)
	}{
		{"a project turned private", w.member, w.unlisted, w.rig.MakePrivate},
		{"its person left the project on its list", w.hidden, w.hidden, w.takeTheMemberOff},
	} {
		run := w.start(t, turn.asker, nil, "")
		claim, err := w.client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "asker"})
		if err != nil || claim.Run == nil || claim.Run.ID != run {
			t.Fatalf("claim the run: %+v, %v", claim.Run, err)
		}
		say := func(text string) {
			t.Helper()
			if _, err := goingrun.Append(t.Context(), w.rig.Database.Pool, run, claim.Run.LeaseToken,
				[]goingrun.Frame{{Name: "text", Data: []byte(`{"text":"` + text + `"}`)}}); err != nil {
				t.Fatalf("store the frame %q: %v", text, err)
			}
			api.ServerGoingRunEventsForTest(w.rig.Served).NotifyRunChanged(run)
		}
		member, memberEnded := w.stream(t, w.member, runPath(run)+"/events")
		token, tokenEnded := w.stream(t, turn.loser, runPath(run)+"/events")
		say("before " + turn.name)
		for _, stream := range []*apitest.GoingStreamSink{member, token} {
			apitest.WaitUntil(t, "the first frame", func() bool { return strings.Contains(stream.Text(), "before "+turn.name) })
		}
		turn.hide(t)
		say(privateWords)
		apitest.WaitUntil(t, "the end of the token's stream, or a frame more", func() bool {
			select {
			case <-tokenEnded:
				return true
			default:
				return strings.Contains(token.Text(), privateWords)
			}
		})
		if sent := token.Text(); strings.Contains(sent, privateWords) || strings.Contains(sent, "event: end") {
			t.Errorf("%s is sent %q after %s, want nothing more", turn.loser.name, sent, turn.name)
		}
		apitest.WaitUntil(t, "the member's second frame", func() bool { return strings.Contains(member.Text(), privateWords) })
		w.stop(t, run)
		testwait.Receive(t, "the end of the token's stream", tokenEnded)
		testwait.Receive(t, "the end of the member's stream", memberEnded)
		if sent := member.Text(); !strings.Contains(sent, "event: end") {
			t.Errorf("the member's stream ends with %q, want the run's end", sent)
		}
	}
}

func TestReadingARunAddsNoStatementWhileEveryProjectIsPublic(t *testing.T) {
	t.Parallel()
	trace := &apitest.ListReadStatements{}
	w := newGoingWorld(t, testserver.TestServerOptions{Tracer: trace, Answerer: &fakeAnswerer{frames: answerOfTheVault()}})
	counted := http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		w.rig.Handler.ServeHTTP(rw, r.WithContext(context.WithValue(r.Context(), apitest.CountedRead{}, true)))
	})
	// The sign-in's own statements are not counted, so that a change of the sign-in leaves this test alone.
	sentStatements := func() []apitest.ListReadStatement {
		t.Helper()
		testserver.AwaitBackgroundWrites(t, w.rig.Served)
		return slices.DeleteFunc(trace.Take(), func(statement apitest.ListReadStatement) bool {
			return !strings.Contains(statement.Sql, "going_") && !strings.Contains(statement.Sql, "graph_nodes") &&
				!strings.HasPrefix(strings.TrimSpace(statement.Sql), access.Marker+"VisibleProjectsSQL")
		})
	}
	for _, caller := range []goingCaller{w.member, w.hidden} {
		run := w.start(t, caller, map[string]string{"project": apitest.PrivateTestProject}, "")
		w.answer(t, run)
		question := w.ask(t, caller, apitest.PrivateTestProject)
		testserver.AwaitBackgroundWrites(t, w.rig.Served)
		for _, route := range []struct {
			method, path       string
			body               any
			status, statements int
		}{
			{http.MethodGet, runPath(run), nil, http.StatusOK, 5},
			{http.MethodGet, runPath(run) + "/plan", nil, http.StatusOK, 5},
			{http.MethodPut, runPath(run) + "/state", stopRun, http.StatusOK, 8},
			{http.MethodGet, runPath(run) + "/events", nil, http.StatusOK, 3},
			{http.MethodPost, apitest.CommandBarRuns, runInput(nil, run), http.StatusCreated, 5},
			{http.MethodPost, apitest.CommandBarRuns, runInput(nil, ""), http.StatusCreated, 3},
			{http.MethodPost, apitest.CommandBarRuns, runInput(map[string]string{"project": "NOWHERE", "issue": "NOWHERE-1"}, ""), http.StatusCreated, 3},
			{http.MethodGet, questionPath(question) + "/stream", nil, http.StatusOK, 1 + 2*len(answerOfTheVault())},
			{http.MethodPut, questionPath(question) + "/cancellation", map[string]string{}, http.StatusOK, 4},
			{http.MethodGet, "/api/v2/references?from=dispatch://interaction/" + question, nil, http.StatusOK, 2},
		} {
			trace.Take()
			answer := caller.send(t, counted, route.method, route.path, route.body)
			sent := sentStatements()
			shown := route.method + " " + strings.NewReplacer(run, "{run}", question, "{question}").Replace(route.path)
			if want := route.statements; answer.Code != route.status || len(sent) != want {
				t.Errorf("%s, %s: %d with %d statements, want %d with %d", caller.name, shown, answer.Code, len(sent), route.status, want)
			}
			if route.status == http.StatusCreated {
				w.count(t, `with ended as (update going_runs set state = 'stopped' where state = 'queued' returning 1) select count(*) from ended`)
			}
		}
		key, input := uuid.NewString(), runInput(map[string]string{"project": apitest.PrivateTestProject}, "")
		apitest.RequireTaken(t, caller.name+" starts a run under a key", w.keyed(t, caller, http.MethodPost, apitest.CommandBarRuns, key, input), http.StatusCreated)
		request, again := caller.request(t, http.MethodPost, apitest.CommandBarRuns, input), httptest.NewRecorder()
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		trace.Take()
		counted.ServeHTTP(again, request)
		if sent := sentStatements(); again.Code != http.StatusCreated || !apitest.Replayed(again) || len(sent) != 1 {
			t.Errorf("%s repeats a start: %d (replayed %t) with %d statements, want 201 again with 1", caller.name, again.Code, apitest.Replayed(again), len(sent))
		}
		w.count(t, `with ended as (update going_runs set state = 'stopped' where state = 'queued' returning 1) select count(*) from ended`)
	}
}

func TestARestrictedMemberWhoLostAPublicProjectReadsNoWordsOfItInARun(t *testing.T) {
	t.Parallel()
	w := newGoingWorld(t, testserver.TestServerOptions{})
	const dave = "dave@example.com"
	restricted := atSignIn("a restricted member", dave)
	testserver.SeedMember(t, w.rig.Database, w.rig.Deps, dave, "restricted", apitest.BrokerTestProject)
	said := "The chart " + w.openIssue + " holds the tide table."
	runs := map[string]string{}
	read := func(reader goingCaller) string {
		t.Helper()
		answer := reader.send(t, w.rig.Handler, http.MethodGet, runPath(runs[reader.name]), nil)
		apitest.RequireTaken(t, reader.name+" reads the run", answer, http.StatusOK)
		return answer.Body.String()
	}
	for _, reader := range []goingCaller{w.member, restricted} {
		run := w.start(t, reader, nil, "")
		claim, err := w.client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "asker"})
		if err != nil || claim.Run == nil || claim.Run.ID != run {
			t.Fatalf("claim run %s: %+v, %v", run, claim.Run, err)
		}
		if _, err := goingrun.Append(t.Context(), w.rig.Database.Pool, run, claim.Run.LeaseToken,
			[]goingrun.Frame{{Name: "reply", Data: []byte(`{"text":"` + said + `"}`)}}); err != nil {
			t.Fatalf("store the reply of run %s: %v", run, err)
		}
		apitest.RequireTaken(t, reader.name+" stops the run", reader.send(t, w.rig.Handler, http.MethodPut, runPath(run)+"/state", stopRun), http.StatusOK)
		runs[reader.name] = run
		if body := read(reader); !strings.Contains(body, said) {
			t.Fatalf("control: while %s reads %s, the run reads %s, want %q", reader.name, apitest.BrokerTestProject, body, said)
		}
	}
	apitest.SeedExec(t, w.rig.Database, "take the restricted member off the public project",
		`delete from project_access where project_key = $1 and principal = $2`, apitest.BrokerTestProject, dave)
	if body := read(restricted); strings.Contains(body, w.openIssue) || strings.Contains(body, "tide table") {
		t.Errorf("after %s no longer names the restricted member, its run reads %s, want none of the words from it", apitest.BrokerTestProject, body)
	}
	if body := read(w.member); !strings.Contains(body, said) {
		t.Errorf("a full member who lost nothing reads the run %s, want %q", body, said)
	}
}
