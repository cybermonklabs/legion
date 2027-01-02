//go:build testhooks

package delivery_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	issueswire "github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	workDaemon      = "the-daemon-of-the-project"
	workOtherDaemon = "the-daemon-of-another-project"
	workReadOnly    = "a-read-only-token"
	workService     = "a-service-with-no-person"
)

type projectWork struct {
	Project  string                 `json:"project"`
	Revision int64                  `json:"revision"`
	Keys     []string               `json:"keys"`
	Unread   *issueswire.RankUnread `json:"unread"`
	Ranks    *projectRanks          `json:"ranks"`
}

type projectRanks struct {
	Order []struct {
		Issue string `json:"issue"`
		Rank  int    `json:"rank"`
	} `json:"order"`
	Unread []struct {
		Issue  string `json:"issue"`
		Code   string `json:"code"`
		Reason string `json:"reason"`
	} `json:"unread"`
	ReadSet   issueswire.RankReadSet `json:"read_set"`
	Revisions issueswire.RankReadSet `json:"rank_revisions"`
}

func (ranks projectRanks) ordered(only []string) []string {
	kept := []string{}
	for _, entry := range ranks.Order {
		if slices.Contains(only, entry.Issue) {
			kept = append(kept, entry.Issue)
		}
	}
	return kept
}

func (ranks projectRanks) of(t *testing.T, issue string) int {
	t.Helper()
	for _, entry := range ranks.Order {
		if entry.Issue == issue {
			return entry.Rank
		}
	}
	t.Fatalf("the ranks %+v leave out %s", ranks.Order, issue)
	return 0
}

func newWorkRig(t *testing.T) *testserver.PrivateProjectRig {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	rig.Broker.Says(workDaemon, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.BrokerTestProject))
	rig.Broker.Says(workOtherDaemon, testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject))
	rig.Broker.Says(workReadOnly, apitest.ReadOnlyToken(rig.Caller.Jkt))
	rig.Broker.Says(workService, apitest.ServiceOnlyToken(rig.Caller.Jkt))
	return rig
}

func seedCycle(t *testing.T, rig *testserver.PrivateProjectRig, issues ...string) {
	t.Helper()
	for at, issue := range issues {
		apitest.SeedExec(t, rig.Database, issue+" in a cycle", `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`,
			issue, issues[(at+1)%len(issues)])
	}
}

func setStatus(t *testing.T, rig *testserver.PrivateProjectRig, status string, issues ...string) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, strings.Join(issues, ", ")+" "+status,
		`update issues set status = $1, closed_at = case when $1 = 'done' then now() end where key = any($2)`, status, issues)
}

func orderPath(project string) string { return "/api/v2/projects/" + project + "/rank-order" }

func workPath(project string) string { return "/api/internal/projects/" + project + "/work" }

func TestTheWorkOfAProjectIsTheOrderOfToday(t *testing.T) {
	t.Parallel()
	rig := newWorkRig(t)
	lower := rig.Issue(t, apitest.BrokerTestProject, "Lower on the board", nil)
	higher := rig.Issue(t, apitest.BrokerTestProject, "Higher on the board", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Of the hidden project", nil)
	for issue, rank := range map[string]string{higher: "a", lower: "b", hidden: "c"} {
		apitest.SetBoardRank(t, rig.Database, issue, rank)
	}
	setStatus(t, rig, "todo", lower, higher, hidden)
	rig.MakePrivate(t)
	const stranger, strangersDaemon = "mallory@example.com", "the-daemon-of-a-person-who-does-not-see-its-project"
	token := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, apitest.PrivateTestProject)
	token.Person = stranger
	rig.Broker.Says(strangersDaemon, token)
	by := func(token string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder { return rig.Send(t, token, http.MethodGet, path, nil) }
	}
	as := func(login string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			request := apitest.BrokerRequest(t, http.MethodGet, path, nil, "", "")
			if login != "" {
				request = apitest.WithPerson(request, login)
			}
			return rig.Serve(request)
		}
	}
	for _, sent := range []struct {
		name, project string
		ask           func(string) *httptest.ResponseRecorder
		status        int
		code          apicode.Code
	}{
		{"the project's daemon", apitest.BrokerTestProject, by(workDaemon), http.StatusOK, apicode.Code{}},
		{"another project's daemon", apitest.BrokerTestProject, by(workOtherDaemon), http.StatusOK, apicode.Code{}},
		{"a read-only token", apitest.BrokerTestProject, by(workReadOnly), http.StatusOK, apicode.Code{}},
		{"a service with no person", apitest.BrokerTestProject, by(workService), http.StatusOK, apicode.Code{}},
		{"a person", apitest.BrokerTestProject, as(apitest.BrokerTestPerson), http.StatusOK, apicode.Code{}},
		{"nobody", apitest.BrokerTestProject, as(""), http.StatusUnauthorized, apicode.NoIdentity},
		{"the owner of the hidden project", apitest.PrivateTestProject, as(apitest.BrokerTestPerson), http.StatusOK, apicode.Code{}},
		{"the daemon of the hidden project", apitest.PrivateTestProject, by(workOtherDaemon), http.StatusOK, apicode.Code{}},
		{"the daemon of the hidden project, whose person does not see it", apitest.PrivateTestProject, by(strangersDaemon), http.StatusOK, apicode.Code{}},
		{"a person who does not see the project", apitest.PrivateTestProject, as(stranger), http.StatusNotFound, apicode.ProjectNotFound},
		{"a daemon that does not see the project", apitest.PrivateTestProject, by(workDaemon), http.StatusNotFound, apicode.ProjectNotFound},
		{"a person, of a project that does not exist", "NONE", as(apitest.BrokerTestPerson), http.StatusNotFound, apicode.ProjectNotFound},
	} {
		order, work := sent.ask(orderPath(sent.project)), sent.ask(workPath(sent.project))
		if order.Code != sent.status || (sent.code != apicode.Code{} && apitest.GateRefusalOf(order).Code != sent.code.Name()) {
			t.Errorf("%s: rank-order answered %d %s, want %d %s", sent.name, order.Code, order.Body.String(), sent.status, sent.code.Name())
		}
		if work.Code != order.Code || work.Body.String() != order.Body.String() {
			t.Errorf("%s: work answered %d %s, want what rank-order answers: %d %s", sent.name, work.Code, work.Body.String(), order.Code, order.Body.String())
		}
	}
	read := apitest.DecodeBody[projectWork](t, by(workDaemon)(workPath(apitest.BrokerTestProject)))
	if !slices.Equal(read.Keys, []string{higher, lower}) || read.Unread != nil || read.Ranks != nil {
		t.Errorf("the daemon reads %+v, want the keys %v alone", read, []string{higher, lower})
	}
	apitest.RequireRefused(t, by(workDaemon)(workPath(apitest.BrokerTestProject)+"?include=ranks"), http.StatusBadRequest, apicode.QueryKeyUnknown.Name())
}

func TestTheWorkOfAProjectWithNoOrderGivesTheRanksOfToday(t *testing.T) {
	t.Parallel()
	rig := newWorkRig(t)
	apitest.EnablePlannedBlockerDelivery(t, rig.Database)
	own := apitest.BrokerTestProject
	issue := func(title, rank, status string, blockedBy ...string) string {
		key := rig.Issue(t, own, title, map[string]any{"blocked_by": blockedBy})
		apitest.SetBoardRank(t, rig.Database, key, rank)
		setStatus(t, rig, status, key)
		return key
	}
	waiting := issue("Waits at one rank with a started issue", "m", "todo")
	started := issue("Started at the rank of the waiting issue", "m", "in_progress")
	lent := issue("Blocks the first of the board", "y", "todo")
	first := issue("First of the board", "a", "todo", lent)
	unranked := issue("At no place of the board", "", "needs_review")
	parked := issue("On the backlog", "c", "backlog")
	triage := issue("In triage", "d", "triage")
	icebox := issue("In the icebox", "z", "icebox")
	closed := issue("Done", "b", "done")
	circleA := issue("Blocks what blocks it", "e", "todo")
	circleB := issue("Is blocked by what it blocks", "f", "in_progress")
	behind := issue("Blocks an issue of the circle", "g", "todo")
	seedCycle(t, rig, circleA, circleB)
	apitest.SeedExec(t, rig.Database, "the issue behind the circle", `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, circleA, behind)

	daemon := func(method, path string, body any) *httptest.ResponseRecorder {
		return rig.Send(t, workDaemon, method, path, body)
	}
	order := apitest.DecodeBody[projectWork](t, daemon(http.MethodGet, orderPath(own), nil))
	answered := daemon(http.MethodGet, workPath(own), nil)
	work := apitest.DecodeStrict[projectWork](t, answered)
	if order.Unread == nil || !reflect.DeepEqual(work.Unread, order.Unread) || work.Revision != order.Revision || work.Project != own || work.Keys != nil || work.Ranks == nil {
		t.Fatalf("work answered %s, want the order unread as rank-order says it, %+v, and ranks", answered.Body.String(), order)
	}
	decide := func(request issueswire.DeliveryRankRequest) issueswire.DeliveryRankDecision {
		t.Helper()
		response := daemon(http.MethodPost, "/api/v2/projects/"+own+"/delivery-rank", request)
		decision := apitest.DecodeBody[issueswire.DeliveryRankDecision](t, response)
		if response.Code != http.StatusOK || decision.Setting == "" {
			t.Fatalf("delivery-rank answered %d %s, want a decision", response.Code, response.Body.String())
		}
		return decision
	}

	ranked := []string{icebox, triage, parked, unranked, first, lent, started, waiting}
	if got := len(work.Ranks.Order); got != len(ranked) {
		t.Errorf("the ranks order %d issues, want each open issue outside the circle, %v: %s", got, ranked, answered.Body.String())
	}
	if slices.ContainsFunc(work.Ranks.Order, func(entry struct {
		Issue string `json:"issue"`
		Rank  int    `json:"rank"`
	}) bool {
		return entry.Issue == closed
	}) {
		t.Errorf("the ranks name %s, which is done", closed)
	}
	for _, line := range [][]string{ranked, {waiting, started}, {lent, first, parked}, {icebox, unranked, waiting}} {
		decision := decide(issueswire.DeliveryRankRequest{Returned: []string{}, Starting: line})
		if got := work.Ranks.ordered(line); !slices.Equal(got, decision.Bands[0].Starting) {
			t.Errorf("the ranks order %v as %v, want what delivery-rank gives: %v", line, got, decision.Bands[0].Starting)
		}
		for key, seq := range decision.ReadSet.Issues {
			if work.Ranks.ReadSet.Issues[key] != seq || work.Ranks.Revisions.Issues[key] != decision.Revisions.Issues[key] {
				t.Errorf("the ranks read %s at %d and revision %d, want %d and %d", key,
					work.Ranks.ReadSet.Issues[key], work.Ranks.Revisions.Issues[key], seq, decision.Revisions.Issues[key])
			}
		}
		if !reflect.DeepEqual(work.Ranks.ReadSet.Projects, decision.ReadSet.Projects) || !reflect.DeepEqual(work.Ranks.Revisions.Projects, decision.Revisions.Projects) {
			t.Errorf("the ranks read the projects %+v at %+v, want %+v at %+v", work.Ranks.ReadSet.Projects, work.Ranks.Revisions.Projects, decision.ReadSet.Projects, decision.Revisions.Projects)
		}
	}
	for _, waiter := range ranked {
		holders := slices.DeleteFunc(slices.Clone(ranked), func(key string) bool { return key == waiter })
		decision := decide(issueswire.DeliveryRankRequest{Returned: []string{}, Starting: []string{waiter}, Holding: holders, Waiting: []string{waiter}})
		for _, holder := range decision.Holders {
			if below := work.Ranks.of(t, waiter) < work.Ranks.of(t, holder.Issue); below != holder.BelowFirst {
				t.Errorf("the ranks put %s below the waiting %s: %t, want what delivery-rank gives: %t", holder.Issue, waiter, below, holder.BelowFirst)
			}
		}
	}
	unread := map[string]issueswire.RankUnread{}
	for _, entry := range work.Ranks.Unread {
		unread[entry.Issue] = issueswire.RankUnread{Code: entry.Code, Reason: entry.Reason}
	}
	if len(unread) != 3 {
		t.Errorf("the ranks leave %+v unread, want the two issues of the circle and the one behind it", unread)
	}
	for _, key := range []string{circleA, circleB, behind} {
		alone := apitest.DecodeBody[issueswire.DeliveryRankUnread](t, daemon(http.MethodPost, "/api/v2/projects/"+own+"/delivery-rank",
			issueswire.DeliveryRankRequest{Returned: []string{}, Starting: []string{key}}))
		if alone.Unread.Code != deliveryrank.RankBound || unread[key] != alone.Unread {
			t.Errorf("the ranks say of %s %+v, want what delivery-rank says: %+v", key, unread[key], alone.Unread)
		}
	}
}

func TestTheWorkAndTheHeldTasksHaveTheReadersOfToday(t *testing.T) {
	t.Parallel()
	rig := newWorkRig(t)
	project := apitest.BrokerTestProject
	setStatus(t, rig, "todo", rig.Issue(t, project, "Of the project of the daemon", nil))
	const listed, ofListed = "listed@other.example", "the-daemon-with-a-listed-person"
	testserver.SeedMember(t, rig.Database, rig.Deps, listed, string(model.MemberRestricted), project)
	daemon := testserver.LiveDaemonTokenOf(rig.Caller.Jkt, project)
	daemon.Person = listed
	rig.Broker.Says(ofListed, daemon)
	for now, today := range map[string]string{
		workPath(project): orderPath(project),
		"/api/internal/projects/" + project + "/held-tasks": "/api/v2/projects/" + project + "/outside-task-grants",
	} {
		answered := 0
		for _, token := range []string{workDaemon, workOtherDaemon, workReadOnly, workService, ofListed} {
			got, want := rig.Send(t, token, http.MethodGet, now, nil), rig.Send(t, token, http.MethodGet, today, nil)
			if want.Code == http.StatusOK {
				answered++
			}
			if got.Code != want.Code || want.Code != http.StatusOK && apitest.GateRefusalOf(got).Code != apitest.GateRefusalOf(want).Code {
				t.Errorf("%s of %s: %d %s, want what %s answers: %d %s", now, token, got.Code, got.Body, today, want.Code, want.Body)
			}
		}
		if answered == 0 {
			t.Errorf("%s answers none of the tokens, want at least the project's daemon", today)
		}
	}
}

func TestTheRanksGoOnlyToWhoeverDeliveryRankAnswers(t *testing.T) {
	t.Parallel()
	rig := newWorkRig(t)
	own := apitest.BrokerTestProject
	a, b := rig.Issue(t, own, "One of the circle", nil), rig.Issue(t, own, "The other of the circle", nil)
	setStatus(t, rig, "todo", a, b)
	seedCycle(t, rig, a, b)
	question := issueswire.DeliveryRankRequest{Returned: []string{}, Starting: []string{a}}
	for token, want := range map[string]struct {
		status int
		code   string
	}{
		workDaemon:          {http.StatusOK, ""},
		apitest.ScopedToken: {http.StatusOK, ""},
		workOtherDaemon:     {http.StatusForbidden, apicode.ProjectScope.Name()},
		apitest.NamingToken: {http.StatusForbidden, apicode.ProjectScope.Name()},
		workReadOnly:        {http.StatusForbidden, apicode.ReadOnlyToken.Name()},
		workService:         {http.StatusForbidden, apicode.SignInRequired.Name()},
	} {
		rank := rig.Send(t, token, http.MethodPost, "/api/v2/projects/"+own+"/delivery-rank", question)
		if rank.Code != want.status || (want.code != "" && apitest.GateRefusalOf(rank).Code != want.code) {
			t.Errorf("%s: delivery-rank answered %d %s, want %d %s", token, rank.Code, rank.Body.String(), want.status, want.code)
		}
		order, work := rig.Send(t, token, http.MethodGet, orderPath(own), nil), rig.Send(t, token, http.MethodGet, workPath(own), nil)
		if order.Code != http.StatusOK || work.Code != http.StatusOK {
			t.Errorf("%s: rank-order answered %d and work %d %s, want 200", token, order.Code, work.Code, work.Body.String())
			continue
		}
		if read := apitest.DecodeBody[projectWork](t, work); (read.Ranks != nil) != (want.code == "") {
			t.Errorf("%s: work answered %s, want ranks: %t", token, work.Body.String(), want.code == "")
		}
		if want.code != "" && work.Body.String() != order.Body.String() {
			t.Errorf("%s: work answered %s, want what rank-order answers: %s", token, work.Body.String(), order.Body.String())
		}
	}
	if person := apitest.DecodeBody[projectWork](t, rig.AsPerson(t, http.MethodGet, workPath(own), nil)); person.Ranks == nil {
		t.Errorf("a person reads %+v, want ranks, as delivery-rank gives them", person)
	}
}

func TestTheRanksCountWhatTheirReaderSees(t *testing.T) {
	t.Parallel()
	rig := newWorkRig(t)
	own := apitest.BrokerTestProject
	middle, last := rig.Issue(t, own, "In the middle", nil), rig.Issue(t, own, "Last, but it blocks a hidden issue", nil)
	a, b := rig.Issue(t, own, "One of the circle", nil), rig.Issue(t, own, "The other of the circle", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Hidden and first", map[string]any{"blocked_by": []string{last}})
	for issue, rank := range map[string]string{hidden: "a", middle: "m", last: "z"} {
		apitest.SetBoardRank(t, rig.Database, issue, rank)
	}
	setStatus(t, rig, "todo", middle, last, a, b, hidden)
	seedCycle(t, rig, a, b)
	rig.MakePrivate(t)
	apitest.SeedExec(t, rig.Database, "the hidden issue's sequence", `update issues set last_seq = 800001123 where key = $1`, hidden)

	outside := rig.Send(t, workDaemon, http.MethodGet, workPath(own), nil)
	if got := apitest.DecodeBody[projectWork](t, outside).Ranks.ordered([]string{last, middle}); !slices.Equal(got, []string{middle, last}) {
		t.Errorf("the daemon reads the order %v, want %v: the hidden issue lends no rank", got, []string{middle, last})
	}
	for _, secret := range []string{hidden, apitest.PrivateTestProject, "800001123"} {
		if strings.Contains(outside.Body.String(), secret) {
			t.Errorf("the daemon's answer names %q: %s", secret, outside.Body.String())
		}
	}
	inside := apitest.DecodeBody[projectWork](t, rig.AsPerson(t, http.MethodGet, workPath(own), nil)).Ranks
	if got := inside.ordered([]string{last, middle}); !slices.Equal(got, []string{last, middle}) || inside.ReadSet.Issues[hidden] != 800001123 {
		t.Errorf("the owner of the hidden project reads the order %v from %+v, want %v with the hidden issue's rank", got, inside.ReadSet, []string{last, middle})
	}
}

func TestTheThreeReadsAnswerTwoUnknownProjectsAlike(t *testing.T) {
	t.Parallel()
	rig := newWorkRig(t)
	const known, missing = apitest.PrivateTestProject, "NONE"
	setStatus(t, rig, "todo", rig.Issue(t, known, "Of a project that its owner alone knows", nil))
	rig.MakePrivate(t)
	const limited = "listed@other.example"
	testserver.SeedMember(t, rig.Database, rig.Deps, limited, string(model.MemberRestricted), apitest.BrokerTestProject)
	as := func(login string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodGet, path, nil, "", ""), login))
		}
	}
	by := func(token string) func(string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder { return rig.Send(t, token, http.MethodGet, path, nil) }
	}
	for reader, ask := range map[string]func(string) *httptest.ResponseRecorder{
		"a person": as("mallory@example.com"), "a limited member": as(limited), "another project's daemon": by(workDaemon),
		"a read-only token": by(workReadOnly), "a token of another project": by(apitest.ScopedToken), "a service with no person": by(workService),
	} {
		for _, read := range []string{"work", "held-tasks", "admission-block"} {
			for _, fault := range []string{"", "?include=ranks", "?as_of=yesterday", "?cursor=none&cursor=none", "?%zz"} {
				one, other := ask("/api/internal/projects/"+known+"/"+read+fault), ask("/api/internal/projects/"+missing+"/"+read+fault)
				if one.Code < http.StatusBadRequest || one.Code != other.Code || strings.ReplaceAll(one.Body.String(), known, missing) != other.Body.String() {
					t.Errorf("%s asks for %s%s: %d %s for the one project and %d %s for the other, want one answer", reader, read, fault, one.Code, one.Body, other.Code, other.Body)
				}
			}
		}
	}
	for _, read := range []string{"work", "admission-block"} {
		if owner := as(apitest.BrokerTestPerson)("/api/internal/projects/" + known + "/" + read); apitest.GateRefusalOf(owner).Code == apicode.ProjectNotFound.Name() {
			t.Errorf("the project's owner asks for its %s: %d %s, want a project that is found", read, owner.Code, owner.Body)
		}
	}
}
