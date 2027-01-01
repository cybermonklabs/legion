//go:build testhooks

package routes_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/legionkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
)

// TestV2RoleHoldersPublicationOfTheStoredSetWritesNothing: a publication naming the set an issue
// already holds, in any order, is the no-op PUT. It answers the stored set as it stands, each
// pair's recorded_at kept, and makes no write: it answers while another transaction holds the
// issue's owner lock, which a write takes before it reads the set (store.LockOwnerAndRead). A
// publication that moves one role to another session is a change, and stores it.
func TestV2RoleHoldersPublicationOfTheStoredSetWritesNothing(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	route := tour.StepRoute(t, testserver.TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-set"})
	issue := tour.Issue(t)
	stored := tour.PublishRoleHolders(t, issue, testserver.TourHolders)

	republished := tour.Request(t, route, testserver.RoleHolderPublication(issue, apitest.ReversedTour(testserver.TourHolders)), "")
	again := tour.AnswersWhileTheIssueLockIsHeld(t, issue.Key, republished)
	if again.Code != http.StatusOK {
		t.Fatalf("the stored set again, in another order: %d %s, want 200 with the set", again.Code, again.Body.String())
	}
	if answer := apitest.DecodeBody[issues.IssueRoleHoldersForTest](t, again); !testserver.SameRoleHolderAnswer(answer, stored) {
		t.Fatalf("the stored set again answered %+v, want the set as it was stored, %+v", answer, stored)
	}

	moved := tour.PublishRoleHolders(t, issue, []issues.IssueRoleHolderForTest{testserver.TourHolders[0], {Role: "tester", Session: "ses-tour-tester-2"}})
	kept := issues.IssueRoleHoldersForTest{Issue: stored.Issue, Holders: stored.Holders[:1]}
	if len(moved.Holders) != 2 || !testserver.SameRoleHolderAnswer(issues.IssueRoleHoldersForTest{Issue: moved.Issue, Holders: moved.Holders[:1]}, kept) ||
		moved.Holders[1].Session != "ses-tour-tester-2" || !moved.Holders[1].RecordedAt.After(stored.Holders[1].RecordedAt) {
		t.Fatalf("the tester moved to another session answered %+v, want the implementer kept as stored (%+v) and the tester's new session recorded anew",
			moved.Holders, stored.Holders[0])
	}
}

// TestV2RoleHoldersPublicationOfAStoredSetWithPlanRolesWritesNothing: #6139 lets a set name
// roles the issues' plans define, which the set stores and answers after Legion's roles, by name. A
// publication naming such a set again, in another order, is the same no-op PUT: it answers while
// another transaction holds the issue's owner lock, which a write takes before it reads the set
// (store.LockOwnerAndRead).
// If this test fails because it is brittle, delete it.
func TestV2RoleHoldersPublicationOfAStoredSetWithPlanRolesWritesNothing(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	route := tour.StepRoute(t, testserver.TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-set"})
	issue := tour.Issue(t)
	holders := []issues.IssueRoleHolderForTest{
		{Role: "zeta-fan", Session: "ses-tour-zeta"},
		{Role: "tester", Session: "ses-tour-tester"},
		{Role: "audit", Session: "ses-tour-audit"},
		{Role: "implementer", Session: "ses-tour-implementer"},
	}
	stored := tour.PublishRoleHolders(t, issue, holders)

	republished := tour.Request(t, route, testserver.RoleHolderPublication(issue, apitest.ReversedTour(holders)), "")
	again := tour.AnswersWhileTheIssueLockIsHeld(t, issue.Key, republished)
	if again.Code != http.StatusOK {
		t.Fatalf("the stored set again, in another order: %d %s, want 200 with the set", again.Code, again.Body.String())
	}
	if answer := apitest.DecodeBody[issues.IssueRoleHoldersForTest](t, again); !testserver.SameRoleHolderAnswer(answer, stored) {
		t.Fatalf("the stored set again answered %+v, want the set as it was stored, %+v", answer, stored)
	}
}

// TestV2RoleHolderSessionSetPublicationOfTheStoredSetWritesNothing: a by-session publication naming
// the set an issue already holds, in another order, is the no-op PUT. It answers the stored set and
// makes no write: it answers while another transaction holds the issue's owner lock, which a write
// takes before it reads the set (store.LockOwnerAndRead). A putChangesNothing that always answered
// false would take the lock and block.
func TestV2RoleHolderSessionSetPublicationOfTheStoredSetWritesNothing(t *testing.T) {
	t.Parallel()
	tour := testserver.NewRouteTour(t)
	route := tour.StepRoute(t, testserver.TourStep{Method: http.MethodPut, Pattern: "/issues/{key}/role-holder-session-set"})
	issue := tour.Issue(t)
	holders := testserver.TourSessionHolders(issue)
	stored := tour.PublishRoleHolderSessionSet(t, issue, holders)
	if fold := testserver.ReadRoleHolders(t, tour.Handler, issue.Key); len(fold.Holders) != 2 ||
		fold.Holders[1].Role != "tester" || fold.Holders[1].Session != "ses-tour-tester-a" {
		t.Fatalf("the fold names %+v, want implementer and the tester's works-step session ses-tour-tester-a", fold.Holders)
	}

	republished := tour.Request(t, route, testserver.RoleHolderPublication(issue, apitest.ReversedTour(holders)), "")
	again := tour.AnswersWhileTheIssueLockIsHeld(t, issue.Key, republished)
	if again.Code != http.StatusOK {
		t.Fatalf("the stored by-session set again, in another order: %d %s, want 200 with the set", again.Code, again.Body.String())
	}
	if answer := apitest.DecodeBody[legionkit.IssueRoleHolderSetForTest](t, again); !testserver.SameRoleHolderSetAnswer(answer, stored) {
		t.Fatalf("the stored by-session set again answered %+v, want the set as it was stored, %+v", answer, stored)
	}
}
