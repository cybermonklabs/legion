package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestAFollowerWithoutARowShowsWhereItsReaderListsIt holds the follower lists, the events, the references and the known
// sessions to one rule for an agent whose use was not recorded: a reader who sees every project reads it, and another
// reader only while their own list of agents shows it. Whoever reads it removes it, and to everybody else its removal
// answers as for an id that does not follow. A silent listener fails none of this, and shows and removes nothing more.
func TestAFollowerWithoutARowShowsWhereItsReaderListsIt(t *testing.T) {
	t.Parallel()
	var silent atomic.Bool
	var asked atomic.Int64
	rig := newSeenSessionsRig(t, nil, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/v1/sessions" {
			return false
		}
		asked.Add(1)
		if !silent.Load() {
			return false
		}
		http.Error(w, "listener restarting", http.StatusServiceUnavailable)
		return true
	})
	rig.served.rosters.ttl, rig.served.rosters.silenceTTL = pastTheRun, pastTheRun
	rig.makePrivate(t)
	issue := rig.issue(t, brokerTestProject, "Followers without a stored row", nil)
	ask := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Ship?"}))
	root := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A thread."}))
	question, thread := "/api/v1/asks/"+ask, "/api/v1/comments/"+root
	for _, base := range []string{question, thread} {
		rig.changeFollowers(t, brokerTestPerson, http.MethodPut, base, seenPlaced, seenLiveOnly, seenHidden)
		rig.followUnknown(t, brokerTestPerson, base)
	}
	follow := []string{seenPlaced, seenLiveOnly, seenHidden, unknownFollower}
	require := func(when, login string, want ...string) {
		t.Helper()
		for _, path := range []string{
			question, question + "/followers", "/api/v2/asks/" + ask + "?include=thread",
			thread + "/followers", "/api/v2/comments/" + root + "/followers",
			"/api/v1/references?kind=followed_by&from=dispatch://" + issue + "/ask/" + ask,
			"/api/v1/issues/" + issue + "/events", "/api/v2/issues/" + issue + "/events?limit=200",
			knownSessionsPath(follow...),
		} {
			response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
			requireTaken(t, when+", GET "+path+" as "+login, response, http.StatusOK)
			for _, session := range follow {
				if shown := strings.Contains(response.Body.String(), session); shown != slices.Contains(want, session) {
					t.Errorf("%s, %s shows %s to %s: %t, want %t: %s", when, path, session, login, shown, !shown, response.Body)
				}
			}
		}
	}
	remove := func(login, base, session string) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, rig.handler, http.MethodDelete, base+"/followers/"+session, nil, login)
	}
	surfaces := []struct{ follow, remove string }{{question, question}, {question, "/api/v2/asks/" + ask}, {thread, thread}}
	requireRefused := func(when, login string, sessions ...string) {
		t.Helper()
		before := followerStoredState(t, rig, issue, ask, root)
		for _, surface := range surfaces {
			absent := remove(login, surface.remove, seenNever)
			if absent.Code != http.StatusNotFound || responseCode(t, absent) != "FOLLOWER_NOT_FOUND" {
				t.Errorf("%s, %s removes an id that does not follow from %s: %d %s, want 404 FOLLOWER_NOT_FOUND", when, login, surface.remove, absent.Code, absent.Body)
			}
			for _, session := range sessions {
				if differences := answerDifferences(remove(login, surface.remove, session), absent, strings.NewReplacer(seenNever, session)); len(differences) > 0 {
					t.Errorf("%s, %s removes %s from %s apart from an id that does not follow: %s", when, login, session, surface.remove, strings.Join(differences, "; "))
				}
			}
		}
		if after := followerStoredState(t, rig, issue, ask, root); after != before {
			t.Errorf("%s, a refused removal by %s changed follower rows, events, sessions, nodes or tuples", when, login)
		}
	}
	require("while the listener answers", brokerTestPerson, follow...)
	for _, reader := range followerReaders {
		if reader.kind == "full" {
			require("while the listener answers", reader.login, seenPlaced, seenLiveOnly)
			requireRefused("while the listener answers", reader.login, seenHidden, unknownFollower)
		} else {
			require("while the listener answers", reader.login, seenPlaced)
			requireRefused("while the listener answers", reader.login, seenLiveOnly, seenHidden, unknownFollower)
		}
	}

	silent.Store(true)
	expireStoredRoster(t, rig.served)
	answered := asked.Load()
	for _, reader := range followerReaders {
		require("while the listener is silent", reader.login, seenPlaced)
		requireRefused("while the listener is silent", reader.login, seenLiveOnly, seenHidden, unknownFollower)
	}
	require("while the listener is silent", brokerTestPerson, follow...)
	if calls := asked.Load() - answered; calls != 1 {
		t.Errorf("the reads and removals asked the silent listener %d times, want its one stored answer reused", calls)
	}
	requireTaken(t, "remove a stored session while the listener is silent", remove(followerReaders[0].login, question, seenPlaced), http.StatusNoContent)

	silent.Store(false)
	expireStoredRoster(t, rig.served)
	for _, reader := range followerReaders {
		if reader.kind != "full" {
			continue
		}
		for _, surface := range surfaces {
			rig.changeFollowers(t, brokerTestPerson, http.MethodPut, surface.follow, seenLiveOnly)
			requireTaken(t, "once the listener answers again, "+reader.login+" removes the live agent from "+surface.remove,
				remove(reader.login, surface.remove, seenLiveOnly), http.StatusNoContent)
			listed := dispatchRequest(t, rig.handler, http.MethodGet, surface.follow+"/followers", nil, brokerTestPerson)
			requireTaken(t, "list the followers after the removal", listed, http.StatusOK)
			if strings.Contains(listed.Body.String(), seenLiveOnly) {
				t.Errorf("%s keeps the live agent that %s removed: %s", surface.follow, reader.login, listed.Body)
			}
		}
	}
	for _, base := range []string{question, thread} {
		requireTaken(t, "a member of the hidden project removes the agent that nothing records", remove(brokerTestPerson, base, unknownFollower), http.StatusNoContent)
	}
}

// TestAHolderWithoutARowShowsToFullMembersAlone: a daemon can name a session that has not used Dispatch yet.
func TestAHolderWithoutARowShowsToFullMembersAlone(t *testing.T) {
	t.Parallel()
	rig := newSeenSessionsRig(t, nil)
	issue := rig.issue(t, brokerTestProject, "Holders without a stored row", nil)
	write := strings.Replace(roleHolderReads[2], "{key}", issue, 1)
	publish := func() *httptest.ResponseRecorder {
		t.Helper()
		request := brokerRequest(t, http.MethodPut, write, map[string]any{
			"holders": []issueRoleHolder{{Role: "architect", Session: seenPlaced}, {Role: "implementer", Session: seenLiveOnly}, {Role: "tester", Session: seenNever}},
			"actor":   daemonSessionOf(brokerTestProject),
		}, "Bearer agent-token", "")
		request.Header.Set("Idempotency-Key", "holders-without-a-row")
		response := rig.serve(request)
		requireTaken(t, "publish the holders", response, http.StatusOK)
		return response
	}
	if first := publish(); !strings.Contains(first.Body.String(), seenNever) || !strings.Contains(first.Body.String(), seenLiveOnly) {
		t.Fatalf("with nothing private, the publication answers %s, want each holder", first.Body)
	}
	if rows := countRows(t, rig.database, `select count(*) from agent_sessions where id = any($1)`, []string{seenLiveOnly, seenNever}); rows != 0 {
		t.Fatalf("the publication left %d stored rows of the two sessions, so nothing here judges a session without one", rows)
	}
	rig.makePrivate(t)
	if repeat := publish(); !replayed(repeat) || !strings.Contains(repeat.Body.String(), seenNever) || !strings.Contains(repeat.Body.String(), seenPlaced) {
		t.Errorf("with a private project, the repeat answers %s, want the kept answer with each holder", repeat.Body)
	}
	holders := []string{seenPlaced, seenLiveOnly, seenNever}
	want := map[string][]string{brokerTestPerson: holders}
	for _, reader := range followerReaders {
		want[reader.login] = []string{seenPlaced}
		if reader.kind == "full" {
			want[reader.login] = holders
		}
	}
	paths := []string{"/api/v1/issues/" + issue + "/collaborators", "/api/v2/issues/" + issue + "/collaborators", "/api/v1/issues/" + issue + "/events"}
	for _, read := range roleHolderReads {
		paths = append(paths, strings.Replace(read, "{key}", issue, 1))
	}
	for login, shown := range want {
		for _, path := range paths {
			response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
			requireTaken(t, "GET "+path+" as "+login, response, http.StatusOK)
			for _, session := range holders {
				if got := strings.Contains(response.Body.String(), session); got != slices.Contains(shown, session) {
					t.Errorf("%s shows %s to %s: %t, want %t: %s", path, session, login, got, !got, response.Body)
				}
			}
		}
	}
}

const (
	firstListed  = "listed-session-a-of-the-shown-project"
	hiddenListed = "listed-session-b-of-the-hidden-project"
	lastListed   = "listed-session-c-of-the-shown-project"
)

type sessionListRig struct {
	*privateProjectRig
	live           atomic.Pointer[[]byte]
	key, ask, root string
}

func newSessionListRig(t *testing.T) *sessionListRig {
	t.Helper()
	rig := &sessionListRig{}
	listener, _ := newBroadcastListener(t, `[]`, func(w http.ResponseWriter, r *http.Request) bool {
		if r.URL.Path != "/v1/sessions" {
			return false
		}
		_, _ = w.Write(*rig.live.Load())
		return true
	})
	rig.list(t, firstListed, hiddenListed, lastListed)
	rig.privateProjectRig = newPrivateProjectRig(t, testServerOptions{lifetime: t.Context(), envoyURL: listener.URL})
	rig.served.rosters.ttl = pastTheRun
	rig.broker.Says(insideDaemonToken, liveDaemonTokenOf(rig.caller.jkt, privateTestProject))
	for _, reader := range followerReaders {
		rig.seedReader(t, reader)
	}
	seedExec(t, rig.database, "the listed sessions", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $4, true, $6), ($2, $5, true, $6), ($3, $4, true, $6)`,
		firstListed, hiddenListed, lastListed, brokerTestProject, privateTestProject, brokerTestPerson)
	endSessionFill(t, rig.database)
	rig.makePrivate(t)
	rig.key = rig.issue(t, brokerTestProject, "Lists that hold a hidden agent", nil)
	rig.ask = createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+rig.key+"/asks", map[string]any{"question": "Ship?"}))
	rig.root = createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+rig.key+"/comments", map[string]any{"body": "A thread."}))
	return rig
}

func (rig *sessionListRig) list(t *testing.T, sessions ...string) {
	t.Helper()
	rows := make([]map[string]any, len(sessions))
	for index, session := range sessions {
		rows[index] = map[string]any{"session_id": session, "title": "", "roles": []string{}, "capabilities": []string{"aside"}, "last_seen": 100}
	}
	encoded, err := json.Marshal(rows)
	if err != nil {
		t.Fatal(err)
	}
	rig.live.Store(&encoded)
}

func (rig *sessionListRig) follow(t *testing.T, method string, sessions ...string) {
	t.Helper()
	rig.changeFollowers(t, brokerTestPerson, method, "/api/v1/asks/"+rig.ask, sessions...)
	rig.changeFollowers(t, brokerTestPerson, method, "/api/v1/comments/"+rig.root, sessions...)
}

func (rig *sessionListRig) planToFollow(t *testing.T, login, session string) string {
	t.Helper()
	arguments, err := json.Marshal(map[string]string{"ask": rig.ask})
	if err != nil {
		t.Fatal(err)
	}
	proposal := agentwire.PlanProposal{Summary: "Follow the question", Changes: []agentwire.PlanChange{{Tool: "dispatch_follow", Arguments: arguments}}}
	caller := model.BrowserActor(login)
	credential := *caller.Credential
	credential.Session = session
	caller.Credential = &credential
	var plan goingplan.Plan
	ctx := store.WithSystemWork(t.Context())
	if err := pgx.BeginFunc(ctx, rig.database.Pool, func(tx pgx.Tx) error {
		backend, err := rig.served.goingPlanBackend(ctx, tx, caller)
		if err != nil {
			return err
		}
		plan, err = goingplan.Build(ctx, goingrun.Run{}, proposal, backend)
		return err
	}); err != nil {
		t.Fatalf("build the plan of %s: %v", login, err)
	}
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// TestAChangeOfAHiddenAgentChangesNoByteOfAList: a hidden agent stops, unfollows and leaves its role to another one of its
// project, which gives it up, and each list that a reader outside the project gets stays the same. A page of N holds N rows
// with the hidden agent inside its window. The control is the same change of a visible agent, which changes each list.
func TestAChangeOfAHiddenAgentChangesNoByteOfAList(t *testing.T) {
	t.Parallel()
	rig := newSessionListRig(t)
	hold := func(holders ...issueRoleHolderSetEntry) {
		t.Helper()
		publishHoldersInside(t, rig.privateProjectRig, rig.key, holders...)
	}
	architect := issueRoleHolderSetEntry{Role: "architect", Session: firstListed}
	tester := issueRoleHolderSetEntry{Role: "tester", Session: lastListed}
	rig.follow(t, http.MethodPut, firstListed, hiddenListed, lastListed)
	hold(architect, issueRoleHolderSetEntry{Role: "implementer", Session: hiddenListed}, tester)

	states := "?id=" + firstListed + "&id=" + hiddenListed + "&id=" + lastListed
	collaborators := "/api/v2/issues/" + rig.key + "/collaborators"
	inside := rig.asPerson(t, http.MethodGet, collaborators, nil)
	requireTaken(t, "read the collaborators as a member of the hidden project", inside, http.StatusOK)
	outsiders := decodeBody[page[json.RawMessage]](t, inside).Total - 1
	pages := map[string]int{"/api/v2/agents?limit=2": 2, "/api/v2/agents/states" + states + "&limit=2": 2}
	pages[fmt.Sprintf("%s?limit=%d", collaborators, outsiders)] = outsiders
	paths := []string{
		"/api/v1/asks/" + rig.ask + "/followers", "/api/v2/asks/" + rig.ask + "?include=thread",
		"/api/v1/comments/" + rig.root + "/followers", "/api/v2/comments/" + rig.root + "/followers",
		"/api/v1/agents", "/api/v1/agents/states" + states, "/api/v1/issues/" + rig.key + "/collaborators",
	}
	for _, read := range roleHolderReads {
		paths = append(paths, strings.Replace(read, "{key}", rig.key, 1))
	}
	logins := []string{brokerTestPerson}
	for _, reader := range followerReaders {
		logins = append(logins, reader.login)
	}
	for path, limit := range pages {
		paths = append(paths, path)
		for _, login := range logins[1:] {
			response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
			requireTaken(t, "GET "+path+" as "+login, response, http.StatusOK)
			body := response.Body.String()
			if rows := decodeBody[page[json.RawMessage]](t, response); len(rows.Items) != limit || rows.Total != limit ||
				strings.Contains(body, hiddenListed) || !strings.Contains(body, firstListed) || !strings.Contains(body, lastListed) {
				t.Errorf("%s gives %s %d of %d rows, want %d of %d with both visible agents: %s", path, login, len(rows.Items), rows.Total, limit, limit, body)
			}
		}
	}

	type read struct{ login, path string }
	readAll := func() map[read]*httptest.ResponseRecorder {
		t.Helper()
		answers := map[read]*httptest.ResponseRecorder{}
		for _, login := range logins {
			for _, path := range paths {
				response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, login)
				requireTaken(t, "GET "+path+" as "+login, response, http.StatusOK)
				answers[read{login, path}] = response
			}
		}
		return answers
	}
	planner := func(login string) string { return fmt.Sprintf("a-planning-agent-%d", slices.Index(logins, login)) }
	plans := map[string]string{}
	for _, login := range logins[1:] {
		plans[login] = rig.planToFollow(t, login, planner(login))
	}

	before := readAll()
	rig.follow(t, http.MethodDelete, hiddenListed)
	const successor = "listed-session-d-of-the-hidden-project"
	seedExec(t, rig.database, "another agent of the hidden project", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, $3)`, successor, privateTestProject, brokerTestPerson)
	hold(architect, issueRoleHolderSetEntry{Role: "implementer", Session: successor}, tester)
	hold(architect, tester)
	rig.list(t, firstListed, lastListed)
	expireStoredRoster(t, rig.served)
	after := readAll()
	for at, answer := range after {
		if at.login == brokerTestPerson {
			if answer.Body.String() == before[at].Body.String() {
				t.Errorf("the change of the hidden agent left %s as it was for a member of its project, so the other reads prove nothing: %s", at.path, answer.Body)
			}
			continue
		}
		if differences := answerDifferences(answer, before[at], strings.NewReplacer()); len(differences) > 0 {
			t.Errorf("a change of the hidden agent alone changed %s for %s: %s", at.path, at.login, strings.Join(differences, "; "))
		}
	}
	for login, plan := range plans {
		if got := rig.planToFollow(t, login, planner(login)); got != plan {
			t.Errorf("a change of the hidden agent alone changed the plan of %s from %s to %s", login, plan, got)
		}
	}

	rig.follow(t, http.MethodDelete, lastListed)
	hold(issueRoleHolderSetEntry{Role: "tester", Session: firstListed})
	rig.list(t, firstListed)
	expireStoredRoster(t, rig.served)
	for at, answer := range readAll() {
		if answer.Body.String() == after[at].Body.String() {
			t.Errorf("a change of a visible agent left %s as it was for %s: %s", at.path, at.login, answer.Body)
		}
	}
	for login, plan := range plans {
		seedStoredSessions(t, rig.database, planner(login))
		rig.changeFollowers(t, brokerTestPerson, http.MethodPut, "/api/v1/asks/"+rig.ask, planner(login))
		if got := rig.planToFollow(t, login, planner(login)); got == plan {
			t.Errorf("the plan of %s does not show that its own agent follows by now: %s", login, got)
		}
	}
}

type shownReach struct{ status, holder string }

func shownReachesIn(t *testing.T, body []byte) (reaches []shownReach, claimants []string) {
	t.Helper()
	var answer any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode %s: %v", body, err)
	}
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			if status, routed := value["route_status"].(string); routed {
				holder, _ := value["route_holder"].(string)
				reaches = append(reaches, shownReach{status, holder})
			}
			if claimed, carried := value["claimant"]; carried {
				claimant, _ := claimed.(string)
				claimants = append(claimants, claimant)
			}
			for _, member := range value {
				walk(member)
			}
		case []any:
			for _, member := range value {
				walk(member)
			}
		}
	}
	walk(answer)
	return reaches, claimants
}

// TestARouteToAHiddenAgentLeadsNowhere: for a reader outside a hidden agent's project, a role that only this agent holds
// answers as one that nobody holds, and its session as an unknown one. A role that a visible agent holds too names the
// visible one, unless the role's name gives a project that the reader does not see: such a role answers as one that nobody
// holds, as in the lists of agents, and in the same words as one of a project that does not exist. The filters list each
// issue by what its fields show.
func TestARouteToAHiddenAgentLeadsNowhere(t *testing.T) {
	t.Parallel()
	rig := newSessionListRig(t)
	live := func(session string, lastSeen int, roles ...string) map[string]any {
		return map[string]any{"session_id": session, "title": "", "state": "live", "roles": roles, "capabilities": []string{"aside"}, "last_seen": lastSeen}
	}
	seenToken, hiddenToken := strings.ToLower(brokerTestProject), strings.ToLower(privateTestProject)
	seenNames := []string{"legion-" + seenToken + "-tester", "legion-" + seenToken + "-" + seenToken + "-7-tester"}
	hiddenNames := []string{"legion-" + hiddenToken + "-tester", "legion-" + seenToken + "-" + hiddenToken + "-7-tester"}
	listed, err := json.Marshal([]map[string]any{
		live(firstListed, 100, "shared-role"), live(hiddenListed, 200, "hidden-role", "shared-role"),
		live(lastListed, 100, slices.Concat([]string{"visible-role"}, seenNames, hiddenNames)...),
	})
	if err != nil {
		t.Fatal(err)
	}
	rig.live.Store(&listed)
	expireStoredRoster(t, rig.served)

	nobody := shownReach{status: model.RouteNoHolder}
	heldBy := func(session string) shownReach { return shownReach{model.RouteLive, session} }
	type routed struct {
		route           string
		inside, outside shownReach
		claimant        string
		key, ask        string
	}
	routes := []routed{
		{route: "role:hidden-role", inside: heldBy(hiddenListed), outside: nobody},
		{route: "role:shared-role", inside: heldBy(hiddenListed), outside: heldBy(firstListed), claimant: hiddenListed},
		{route: "role:visible-role", inside: heldBy(lastListed), outside: heldBy(lastListed)},
		{route: "role:vacant-role", inside: nobody, outside: nobody, claimant: firstListed},
		{route: "session:" + hiddenListed, inside: heldBy(hiddenListed), outside: nobody, claimant: hiddenListed},
		{route: "session:" + lastListed, inside: heldBy(lastListed), outside: heldBy(lastListed), claimant: firstListed},
		{route: "session:" + seenNever, inside: nobody, outside: nobody},
	}
	for _, role := range seenNames {
		routes = append(routes, routed{route: "role:" + role, inside: heldBy(lastListed), outside: heldBy(lastListed)})
	}
	for _, role := range hiddenNames {
		routes = append(routes, routed{route: "role:" + role, inside: heldBy(lastListed), outside: nobody})
	}
	projects := map[string]string{hiddenListed: privateTestProject, firstListed: brokerTestProject}
	for index := range routes {
		each := &routes[index]
		each.key = rig.issue(t, brokerTestProject, fmt.Sprintf("Routed issue %d", index), nil)
		each.ask = createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+each.key+"/asks", map[string]any{"question": "Ship?"}))
		seedExec(t, rig.database, "the route of "+each.key, `update issues set route = $2 where key = $1`, each.key, each.route)
		if each.claimant != "" {
			rig.claimAs(t, each.key, each.claimant, projects[each.claimant])
		}
	}

	compared := routes[0]
	compared.key = rig.issue(t, brokerTestProject, "An issue whose route changes", nil)
	compared.ask = createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+compared.key+"/asks", map[string]any{"question": "Ship?"}))
	moment := regexp.MustCompile(`\d{4}-\d\d-\d\dT[0-9:.]+Z`)

	readers := append([]followerReader{{login: brokerTestPerson, kind: "full"}}, followerReaders...)
	for _, reader := range readers {
		inside := reader.login == brokerTestPerson
		missing := map[string]string{}
		for _, role := range append([]string{"legion-nosuch-tester"}, hiddenNames...) {
			if inside {
				break
			}
			seedExec(t, rig.database, "the route of "+compared.key, `update issues set route = $2 where key = $1`, compared.key, "role:"+role)
			for _, path := range []string{
				"/api/v1/issues/" + compared.key, "/api/v2/issues/" + compared.key + "?include=reach",
				"/api/v1/asks/" + compared.ask, "/api/v2/asks/" + compared.ask + "?include=thread",
			} {
				response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, reader.login)
				requireTaken(t, "GET "+path+" as "+reader.login, response, http.StatusOK)
				said := moment.ReplaceAllString(strings.ReplaceAll(response.Body.String(), role, "ROLE"), "MOMENT")
				if want, read := missing[path]; !read {
					missing[path] = said
				} else if said != want {
					t.Errorf("%s answers %s for the role %s: %s, want what a role of no project gets: %s", path, reader.login, role, said, want)
				}
			}
		}
		for _, each := range routes {
			want, claimant := each.outside, each.claimant
			if inside {
				want = each.inside
			} else if claimant == hiddenListed {
				claimant = ""
			}
			issues := []string{"/api/v1/issues/" + each.key, "/api/v2/issues/" + each.key + "?include=reach"}
			questions := []string{
				"/api/v1/asks/" + each.ask, "/api/v2/asks/" + each.ask + "?include=thread",
				"/api/v1/issues/" + each.key + "/asks?thread=1", "/api/v2/issues/" + each.key + "/asks?include=thread",
			}
			if reader.kind == "full" {
				questions = append(questions, "/api/v2/me/inbox?waiting_on=anyone&issue="+each.key)
			}
			for _, path := range slices.Concat(issues, questions) {
				response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, reader.login)
				requireTaken(t, "GET "+path+" as "+reader.login, response, http.StatusOK)
				reaches, claimants := shownReachesIn(t, response.Body.Bytes())
				if len(reaches) == 0 || slices.ContainsFunc(reaches, func(got shownReach) bool { return got != want }) {
					t.Errorf("%s shows %s that %s leads to %+v, want %+v", path, reader.login, each.route, reaches, want)
				}
				if slices.Contains(questions, path) &&
					(len(claimants) == 0 || slices.ContainsFunc(claimants, func(got string) bool { return got != claimant })) {
					t.Errorf("%s shows %s the claimants %q, want %q", path, reader.login, claimants, claimant)
				}
				if !inside && !strings.Contains(each.route, hiddenListed) && strings.Contains(response.Body.String(), hiddenListed) {
					t.Errorf("%s names the hidden agent to %s: %s", path, reader.login, response.Body)
				}
			}
		}
		for _, status := range []string{model.RouteLive, model.RouteNoHolder} {
			for _, listing := range []struct {
				path     string
				takeable bool
			}{
				{path: "/api/v1/issues?project=" + brokerTestProject},
				{path: "/api/v2/issues?limit=100&project=" + brokerTestProject},
				{path: "/api/v2/issues?limit=100&claim=takeable&project=" + brokerTestProject, takeable: true},
			} {
				path := listing.path + "&route_status=" + status
				response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, reader.login)
				requireTaken(t, "GET "+path+" as "+reader.login, response, http.StatusOK)
				for _, each := range routes {
					if listing.takeable && each.claimant != "" {
						continue
					}
					want := each.outside
					if inside {
						want = each.inside
					}
					if got := strings.Contains(response.Body.String(), `"key":"`+each.key+`"`); got != (want.status == status) {
						t.Errorf("%s lists the issue routed to %s for %s: %t, want %t", path, each.route, reader.login, got, !got)
					}
				}
			}
		}
	}
}

func (rig *sessionListRig) claimAs(t *testing.T, key, session, project string) {
	t.Helper()
	seedExec(t, rig.database, "the claim of "+session, `update issues set claimed_at = now(),
		claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text, 'project', $3::text) where key = $1`, key, session, project)
}

// TestAPlanHidesAHolderThatItsPersonMayNotSee: the plan of a command bar run gives a claim's hidden holder as the actor
// that names nobody, as the issue does. The run still finds that another agent took the claim, although both holders look
// alike to its person.
func TestAPlanHidesAHolderThatItsPersonMayNotSee(t *testing.T) {
	t.Parallel()
	rig := newSessionListRig(t)
	for _, login := range []string{brokerTestPerson, followerReaders[0].login} {
		rig.claimAs(t, rig.key, hiddenListed, privateTestProject)
		path, _ := proposeClaim(t, rig.privateProjectRig, login, rig.key)
		require := func(when string, response *httptest.ResponseRecorder, session string) goingplan.Plan {
			t.Helper()
			requireTaken(t, when+" as "+login, response, http.StatusOK)
			body, want := response.Body.String(), goingplan.Holder{Kind: "session", ID: session}
			if login != brokerTestPerson {
				want = goingplan.Holder{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
			}
			plan := decodeBody[goingplan.Plan](t, response)
			if len(plan.Rows) != 1 || plan.Rows[0].Claim == nil || *plan.Rows[0].Claim != want ||
				!goingplan.SameValue(plan.Rows[0].Before, goingValue(want)) || strings.Contains(body, session) != (want.ID == session) {
				t.Fatalf("%s, the plan of %s is %s, want the holder %+v", when, login, body, want)
			}
			return plan
		}
		read := func() *httptest.ResponseRecorder {
			t.Helper()
			return dispatchRequest(t, rig.handler, http.MethodGet, path+"/plan", nil, login)
		}
		shown := require("once proposed", read(), hiddenListed)
		rig.claimAs(t, rig.key, firstListed, privateTestProject)
		review := dispatchRequest(t, rig.handler, http.MethodPut, path+"/plan-review", map[string]any{
			"decision": "approve", "plan": shown.Number, "version": shown.Version, "rows": []commandTick{{Row: 0, Tick: true}},
		}, login)
		reviewed := require("approved after another agent took the claim", review, firstListed)
		if reviewed.State != "waiting" || reviewed.Version == shown.Version {
			t.Errorf("another agent took the claim, and the approval of %s left the plan %s in version %s, want a new version that waits",
				login, reviewed.State, reviewed.Version)
		}
		require("read again", read(), firstListed)
	}
}
