package api

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func init() { addTourSteps("role-holders", roleHoldersTourSteps) }

// roleHoldersTourSteps are the route tour's steps of an issue's role holders: the read, the
// publication the issue's daemon makes, and that publication again naming the stored set in
// another order.
func roleHoldersTourSteps() []tourStep {
	issueMissing := []tourMissing{{Param: "key", Value: "NOPE-404", Code: apicode.IssueNotFound}}
	return []tourStep{
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/role-holder-set", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"key": tour.issue(t).Key}, As: tourPerson("alice")}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-set", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return roleHoldersPublication(tour.issue(t), tourHolders)
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-set", Name: "the set it holds, in another order",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.publishRoleHolders(t, issue, tourHolders)
				return roleHoldersPublication(issue, reversed(tourHolders))
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodGet, Pattern: "/issues/{key}/role-holder-session-set", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return tourRequest{Path: map[string]string{"key": tour.issue(t).Key}, As: tourPerson("alice")}
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-session-set", Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				return roleHolderSessionPublication(tour.issue(t), tourSessionHolders)
			},
			Missing: issueMissing,
		},
		{
			Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-session-set", Name: "the set it holds, in another order",
			Status: http.StatusOK,
			Setup: func(t *testing.T, tour *routeTour) tourRequest {
				issue := tour.issue(t)
				tour.send(t, tour.stepRoute(t, tourStep{Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-session-set"}),
					roleHolderSessionPublication(issue, tourSessionHolders), "")
				return roleHolderSessionPublication(issue, reversedSession(tourSessionHolders))
			},
			Missing: issueMissing,
		},
	}
}

// tourHolders is the set the tour publishes: two roles, in workflow order.
var tourHolders = []issueRoleHolder{
	{Role: "implementer", Session: "ses-tour-implementer"},
	{Role: "tester", Session: "ses-tour-tester"},
}

// tourSessionHolders is the by-session set the tour publishes to the session-set route, with no
// claim (which the route takes), so it needs no claim token of the tour's dynamic issue.
var tourSessionHolders = []issueRoleHolderSetEntry{
	{Role: "implementer", Session: "ses-tour-implementer"},
	{Role: "tester", Session: "ses-tour-tester"},
}

// reversedSession is holders in the opposite order, holders itself left as it was.
func reversedSession(holders []issueRoleHolderSetEntry) []issueRoleHolderSetEntry {
	turned := make([]issueRoleHolderSetEntry, len(holders))
	for index, holder := range holders {
		turned[len(holders)-1-index] = holder
	}
	return turned
}

// roleHolderSessionPublication is the by-session publication of holders on issue as its project's
// Legion daemon sends it.
func roleHolderSessionPublication(issue tourIssue, holders []issueRoleHolderSetEntry) tourRequest {
	return tourRequest{
		Path: map[string]string{"key": issue.Key},
		Body: map[string]any{
			"holders": holders,
			"actor":   map[string]any{"kind": "session", "id": legionDaemonSessionOf(issue.Key)},
		},
		As: tourBearer("agent-token"),
	}
}

// reversed is holders in the opposite order, holders itself left as it was.
func reversed(holders []issueRoleHolder) []issueRoleHolder {
	turned := make([]issueRoleHolder, len(holders))
	for index, holder := range holders {
		turned[len(holders)-1-index] = holder
	}
	return turned
}

// roleHoldersPublication is the publication of holders on issue as its project's Legion daemon
// sends it: the shared token, naming the daemon's session in actor.
func roleHoldersPublication(issue tourIssue, holders []issueRoleHolder) tourRequest {
	return tourRequest{
		Path: map[string]string{"key": issue.Key},
		Body: map[string]any{
			"holders": holders,
			"actor":   map[string]any{"kind": "session", "id": legionDaemonSessionOf(issue.Key)},
		},
		As: tourBearer("agent-token"),
	}
}

// publishRoleHolders stores holders as issue's set through the /api/v2 route, answering the set
// stored.
func (tour *routeTour) publishRoleHolders(t *testing.T, issue tourIssue, holders []issueRoleHolder) issueRoleHolders {
	t.Helper()
	published := tour.send(t, tour.stepRoute(t, tourStep{Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-set"}),
		roleHoldersPublication(issue, holders), "")
	if published.Code != http.StatusOK {
		t.Fatalf("publish the role holders of %s: %d %s", issue.Key, published.Code, published.Body.String())
	}
	return decodeBody[issueRoleHolders](t, published)
}

// TestV2RoleHoldersPublicationOfTheStoredSetWritesNothing: a publication naming the set an issue
// already holds, in any order, is the no-op PUT of decision 8. It answers the stored set as it
// stands, each pair's recorded_at kept, and makes no write: it answers while another transaction
// holds the issue's row, which a write's lock would wait on. A publication that moves one role
// to another session is a change, and stores it.
func TestV2RoleHoldersPublicationOfTheStoredSetWritesNothing(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	route := tour.stepRoute(t, tourStep{Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-set"})
	issue := tour.issue(t)
	stored := tour.publishRoleHolders(t, issue, tourHolders)

	holding, err := tour.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds the issue: %v", err)
	}
	defer holding.Rollback(t.Context())
	if _, err := holding.Exec(t.Context(), `select key from issues where key = $1 for update`, issue.Key); err != nil {
		t.Fatalf("lock the issue row: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	republished := tour.request(t, route, roleHoldersPublication(issue, reversed(tourHolders)), "")
	go func() { answered <- tour.serve(republished) }()
	select {
	case again := <-answered:
		if again.Code != http.StatusOK {
			t.Fatalf("the stored set again, in another order: %d %s, want 200 with the set", again.Code, again.Body.String())
		}
		if answer := decodeBody[issueRoleHolders](t, again); !sameRoleHolderAnswer(answer, stored) {
			t.Fatalf("the stored set again answered %+v, want the set as it was stored, %+v", answer, stored)
		}
	case <-time.After(10 * time.Second):
		_ = holding.Rollback(t.Context())
		<-answered
		t.Fatal("the stored set again waited on the lock of the issue's row: it wrote, where an equal publication writes nothing")
	}
	if err := holding.Rollback(t.Context()); err != nil {
		t.Fatalf("release the issue row: %v", err)
	}

	moved := tour.publishRoleHolders(t, issue, []issueRoleHolder{tourHolders[0], {Role: "tester", Session: "ses-tour-tester-2"}})
	kept := issueRoleHolders{Issue: stored.Issue, Holders: stored.Holders[:1]}
	if len(moved.Holders) != 2 || !sameRoleHolderAnswer(issueRoleHolders{Issue: moved.Issue, Holders: moved.Holders[:1]}, kept) ||
		moved.Holders[1].Session != "ses-tour-tester-2" || !moved.Holders[1].RecordedAt.After(stored.Holders[1].RecordedAt) {
		t.Fatalf("the tester moved to another session answered %+v, want the implementer kept as stored (%+v) and the tester's new session recorded anew",
			moved.Holders, stored.Holders[0])
	}
}

// TestV2RoleHoldersPublicationOfAStoredSetWithDeploymentRolesWritesNothing: #6139 lets a set name
// roles the deployment defines, which the set stores and answers after Legion's roles, by name. A
// publication naming such a set again, in another order, is the same no-op PUT: it answers while
// another transaction holds the issue's owner lock, which a write takes before it reads the set
// (store.LockOwnerAndRead).
func TestV2RoleHoldersPublicationOfAStoredSetWithDeploymentRolesWritesNothing(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	route := tour.stepRoute(t, tourStep{Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-set"})
	issue := tour.issue(t)
	holders := []issueRoleHolder{
		{Role: "zeta-fan", Session: "ses-tour-zeta"},
		{Role: "tester", Session: "ses-tour-tester"},
		{Role: "audit", Session: "ses-tour-audit"},
		{Role: "implementer", Session: "ses-tour-implementer"},
	}
	stored := tour.publishRoleHolders(t, issue, holders)

	holding, err := tour.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds the issue: %v", err)
	}
	defer holding.Rollback(t.Context())
	if err := store.LockOwner(t.Context(), holding, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("take the issue's owner lock: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	republished := tour.request(t, route, roleHoldersPublication(issue, reversed(holders)), "")
	go func() { answered <- tour.serve(republished) }()
	select {
	case again := <-answered:
		if again.Code != http.StatusOK {
			t.Fatalf("the stored set again, in another order: %d %s, want 200 with the set", again.Code, again.Body.String())
		}
		if answer := decodeBody[issueRoleHolders](t, again); !sameRoleHolderAnswer(answer, stored) {
			t.Fatalf("the stored set again answered %+v, want the set as it was stored, %+v", answer, stored)
		}
	case <-time.After(10 * time.Second):
		_ = holding.Rollback(t.Context())
		<-answered
		t.Fatal("the stored set again waited on the issue's owner lock: it wrote, where an equal publication writes nothing")
	}
}

// publishRoleHolderSessionSet stores holders as issue's by-session set through the role-holder-
// session-set route, answering the set stored.
func (tour *routeTour) publishRoleHolderSessionSet(t *testing.T, issue tourIssue, holders []issueRoleHolderSetEntry) issueRoleHolderSet {
	t.Helper()
	published := tour.send(t, tour.stepRoute(t, tourStep{Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-session-set"}),
		roleHolderSessionPublication(issue, holders), "")
	if published.Code != http.StatusOK {
		t.Fatalf("publish the by-session set of %s: %d %s", issue.Key, published.Code, published.Body.String())
	}
	return decodeBody[issueRoleHolderSet](t, published)
}

// TestV2RoleHolderSessionSetPublicationOfTheStoredSetWritesNothing: a by-session publication naming
// the set an issue already holds, in another order, is the no-op PUT of decision 8. It answers the
// stored set and makes no write: it answers while another transaction holds the issue's owner lock,
// which a write takes before it reads the set (store.LockOwnerAndRead). A putChangesNothing that
// always answered false would take the lock and block.
func TestV2RoleHolderSessionSetPublicationOfTheStoredSetWritesNothing(t *testing.T) {
	t.Parallel()
	tour := newRouteTour(t)
	route := tour.stepRoute(t, tourStep{Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-session-set"})
	issue := tour.issue(t)
	stored := tour.publishRoleHolderSessionSet(t, issue, tourSessionHolders)

	holding, err := tour.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatalf("begin the transaction that holds the issue: %v", err)
	}
	defer holding.Rollback(t.Context())
	if err := store.LockOwner(t.Context(), holding, store.IssueOwner(issue.Key)); err != nil {
		t.Fatalf("take the issue's owner lock: %v", err)
	}
	answered := make(chan *httptest.ResponseRecorder, 1)
	republished := tour.request(t, route, roleHolderSessionPublication(issue, reversedSession(tourSessionHolders)), "")
	go func() { answered <- tour.serve(republished) }()
	select {
	case again := <-answered:
		if again.Code != http.StatusOK {
			t.Fatalf("the stored by-session set again, in another order: %d %s, want 200 with the set", again.Code, again.Body.String())
		}
		if answer := decodeBody[issueRoleHolderSet](t, again); !sameRoleHolderSetAnswer(answer, stored) {
			t.Fatalf("the stored by-session set again answered %+v, want the set as it was stored, %+v", answer, stored)
		}
	case <-time.After(10 * time.Second):
		_ = holding.Rollback(t.Context())
		<-answered
		t.Fatal("the by-session set again waited on the issue's owner lock: it wrote, where an equal publication writes nothing")
	}
}

// sameRoleHolderSetAnswer reports whether two by-session answers name one issue and one set, each
// pair recorded at one instant, with its claim and works_step (the members putChangesNothing, the
// no-op check, compares).
func sameRoleHolderSetAnswer(left, right issueRoleHolderSet) bool {
	return left.Issue == right.Issue && slices.EqualFunc(left.Holders, right.Holders, func(a, b issueRoleHolderSetRecord) bool {
		return a.Role == b.Role && a.Session == b.Session && a.Claim == b.Claim && a.WorksStep == b.WorksStep && a.RecordedAt.Equal(b.RecordedAt)
	})
}

// sameRoleHolderAnswer reports whether two answers name one issue and one set, each pair recorded
// at one instant (sameRoleHolders, which a write compares by, reads the pairs alone).
func sameRoleHolderAnswer(left, right issueRoleHolders) bool {
	return left.Issue == right.Issue && slices.EqualFunc(left.Holders, right.Holders, func(a, b issueRoleHolderRecord) bool {
		return a.Role == b.Role && a.Session == b.Session && a.RecordedAt.Equal(b.RecordedAt)
	})
}
