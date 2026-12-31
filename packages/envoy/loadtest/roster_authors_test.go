package main

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
)

const (
	editCommentMount   = "PATCH /api/v1/comments/{id}"
	retractResultMount = "POST /api/v1/results/{id}/retract"
)

func authoredEntry(mount string, perSecond float64) *mixEntry {
	method, route, _ := strings.Cut(mount, " ")
	return &mixEntry{Name: mount, Method: method, Route: route, Kind: kindWrite, total: perSecond, rates: map[string]float64{"session": perSecond}}
}

func authoredPool(authors ...string) *mixTargetPool {
	pool := newMixTargetPool(false, nil)
	for i, author := range authors {
		id := author + "-" + strconv.Itoa(i)
		pool.hold(mixTarget{id: id, source: id, session: author})
	}
	return pool
}

func TestTheSessionsWithTheMostPlannedWritesToTheirItemsRegisterFirst(t *testing.T) {
	t.Parallel()
	s := &mixSetup{registered: 2, entries: []*mixEntry{authoredEntry(editCommentMount, 60), authoredEntry(retractResultMount, 30),
		{Name: "POST /api/v1/issues", Method: "POST", Route: "/api/v1/issues", Kind: kindWrite, total: 90, rates: map[string]float64{"user": 90}}}}
	plan, err := planRosterAuthors(s, map[string]*mixTargetPool{
		editCommentMount: authoredPool("popular", "popular", "popular", "rare", ""), retractResultMount: authoredPool("recorder")})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(plan.RegisteredIDs, []string{"popular", "recorder"}) || plan.RequiredAuthorSessions != 3 || plan.RegisteredAuthorSessions != 2 || plan.AuthorWriteShare != 0.5 {
		t.Errorf("the plan registers %+v, want popular (45 a second) and recorder (30) before rare (15), whose routes are half of the writes", plan)
	}
	if want := []rosterAuthorPool{{editCommentMount, 60, 4, 3}, {retractResultMount, 30, 1, 1}}; !slices.Equal(plan.AuthorPools, want) {
		t.Errorf("the pools are %+v, want %+v", plan.AuthorPools, want)
	}
	s.registered = 5
	if plan, err = planRosterAuthors(s, map[string]*mixTargetPool{editCommentMount: authoredPool("popular", "legion-daemon:ACME")}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"popular", "ses-lg-0000", "ses-lg-0001", "ses-lg-0002", "ses-lg-0003"}; !slices.Equal(plan.RegisteredIDs, want) {
		t.Errorf("a population larger than its authors registers %v, want %v: a daemon's id is no session's", plan.RegisteredIDs, want)
	}
}

func TestAnAuthorsWriteOnABrokersTokenRegistersItsAuthor(t *testing.T) {
	t.Parallel()
	onBroker := &mixRoute{Peers: mixPeers{Credentials: map[string]mixCount{accesslog.KindBrokerToken: {Requests: 3}, accesslog.KindSharedToken: {Requests: 1}}}}
	for mount, want := range map[string]float64{editCommentMount: 60, retractResultMount: 60, editAskMount: 15, "POST /api/v1/issues": 0} {
		e := authoredEntry(mount, 60)
		e.source = onBroker
		if got := e.authoredPerSecond(); got != want {
			t.Errorf("%s sends %g of its 60 a second as an item's author, want %g", mount, got, want)
		}
	}
}

func TestARouteLeftWithNoItemOfARegisteredSessionIsRefused(t *testing.T) {
	t.Parallel()
	s := &mixSetup{registered: 1, entries: []*mixEntry{authoredEntry(editCommentMount, 60), authoredEntry(retractResultMount, 30)}}
	_, err := planRosterAuthors(s, map[string]*mixTargetPool{editCommentMount: authoredPool("writer"), retractResultMount: authoredPool("recorder")})
	if err == nil || !strings.Contains(err.Error(), retractResultMount) {
		t.Errorf("a plan that registers no session with a result gave %v, want a refusal naming the route", err)
	}
	if _, err := planRosterAuthors(s, map[string]*mixTargetPool{editCommentMount: authoredPool("writer"), retractResultMount: authoredPool("")}); err != nil {
		t.Errorf("a copy that holds no session's result was refused: %v", err)
	}
}

func TestTheBrokerTokensSessionRegistersWhereTheMixPresentsIt(t *testing.T) {
	t.Parallel()
	read := &mixEntry{Name: "GET /api/v1/issues/{key}", Method: "GET", Route: "/api/v1/issues/{key}", Kind: kindRead, total: 1, rates: map[string]float64{"broker-token": 1}}
	plan, err := planRosterAuthors(&mixSetup{registered: 2, entries: []*mixEntry{read}}, nil)
	if err != nil || !slices.Equal(plan.RegisteredIDs, []string{mixBrokerSession, "ses-lg-0000"}) {
		t.Errorf("the plan registers %v (%v), want the broker token's session first", plan.RegisteredIDs, err)
	}
}
