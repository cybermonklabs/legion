//go:build testhooks

// Before the CI serving switch, a check that reads the listener's record of an installed parent's
// pull request at its head, a fork's commit, where that record is incomplete (RunsWhole false),
// asks a whole read of the parent's pull request, as main asked one at that head (review round 5,
// finding 3). PR-only: it calls the settler's listener read with this branch's subject shape (a
// parent's row key beside the fork's commit).
package checks_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	apiMoveDelivery "github.com/sjawhar/envoy/internal/dispatch/api/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// partialParentRecords is the listener's record of each repository's pull request #70 at
// eachHeadH1, by repository.
type partialParentRecords map[string]cirecord.State

func (r partialParentRecords) Head(_ context.Context, owner, repo, number, sha string) (cirecord.State, bool, error) {
	state, held := r[strings.ToLower(owner+"/"+repo)]
	return state, held && number == "70" && sha == apitest.EachHeadH1, nil
}

// partialParentState is repo's record of #70 at eachHeadH1 holding lint's success alone, whole or
// not (RunsWhole).
func partialParentState(repo string, whole bool) cirecord.State {
	owner, name, _ := strings.Cut(repo, "/")
	lint := cirecord.Check{Name: "lint", AppID: contracts.GithubActionsAppID, SuiteID: "100", Status: "completed", Conclusion: "success",
		StartedAt: apitest.CiRunStartedAt, CompletedAt: apitest.CiRunCompletedAt, ObservedAt: apitest.CiRunCompletedAt}
	lint.CheckRunID = 911
	state := cirecord.State{Owner: owner, Repo: name, Number: "70", SHA: apitest.EachHeadH1, RunsWhole: whole,
		Checks: map[string]cirecord.Check{"lint": lint}, SuiteFacts: apitest.BridgeSuiteFacts()}
	state.SettledHash = state.Hash()
	return state
}

// TestAnIncompleteParentListenerRecordAsksAWholeReadOfTheParentsPullRequest: the settler's read of
// k3, whose ci_repo names the parent, at the head of the parent's pull request #70, the fork's
// commit, where the parent's record is incomplete and the fork's whole, asks a whole read of #70's
// row, which the head's subject would otherwise lose (the read keeps only the commit repository's
// group's asks).
//
// Control: k3 scoped to the fork, whose record is incomplete while the parent's is whole, asks the
// same row's whole read, as before.
//
// Mutant: the read keeps only the commit repository's group's asks (M-ParentWholeReadDropped).
func TestAnIncompleteParentListenerRecordAsksAWholeReadOfTheParentsPullRequest(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, scope string
		parentWhole bool
	}{{"parent-scoped, the parent's record incomplete", matrixParent, false}, {"control, fork-scoped, the fork's record incomplete", matrixFork, true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			records := partialParentRecords{
				strings.ToLower(matrixParent): partialParentState(matrixParent, row.parentWhole),
				strings.ToLower(matrixFork):   partialParentState(matrixFork, !row.parentWhole),
			}
			check := apitest.StateCheckBlock("k3", apitest.CheckStatesJob)
			check.CIRepo = row.scope
			pull := checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{Number: 70, RowRepo: matrixParent})
			_, _, whole, err := apiMoveDelivery.CheckStatesListenerCIAtForTest(t.Context(), records, checkkit.CheckStateHead{
				Repo: matrixFork, Sha: apitest.EachHeadH1, Checks: []displaymodel.CheckBlock{check},
				PullRequests: []checkkit.CheckStatePullRequestForTest{*pull},
			})
			if err != nil {
				t.Fatalf("the settler's read at %.7s: %v", apitest.EachHeadH1, err)
			}
			asks := apiMoveDelivery.CiWholeReadsAskForTest(&whole)
			if want := *apiMoveDelivery.NewCheckStatePRRowForTest(apiMoveDelivery.CheckStatePRRowFieldsForTest{Repo: matrixParent, Number: 70}); !slices.Contains(asks, want) {
				t.Errorf("the settler's read asks whole reads of %+v, want %+v among them", asks, want)
			}
		})
	}
}

// TestASecondSettleKeepsAStandingWholeReadRequestOfAnIncompleteParentRecord: a settle after the
// request already stands at the head (wholeRead == head.sha), where the parent's record is still
// incomplete and the fork's is complete, clears nothing: the parent group asks no new read, since
// the request it needs stands, and the fork group's clear of the same row would delete it before
// the reconcile reads the parent (review round 6, blocker 1).
//
// Control: the parent's record complete too, where the row's request is cleared.
//
// Mutant: every group clears or keeps the row's own whole read (no OrdinaryRepo check) and the
// merge filters clears against new asks alone (M-ClearOverStandingRequest). Either one alone
// leaves the request standing, so the test catches them only together.
func TestASecondSettleKeepsAStandingWholeReadRequestOfAnIncompleteParentRecord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		parentWhole bool
		cleared     bool
	}{{"the parent's record still incomplete", false, false}, {"control, the parent's record complete", true, true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			records := partialParentRecords{
				strings.ToLower(matrixParent): partialParentState(matrixParent, row.parentWhole),
				strings.ToLower(matrixFork):   partialParentState(matrixFork, true),
			}
			parentScoped := apitest.StateCheckBlock("k3", apitest.CheckStatesJob)
			parentScoped.CIRepo = matrixParent
			forkScoped := apitest.StateCheckBlock("k4", apitest.CheckStatesJob)
			forkScoped.CIRepo = matrixFork
			// OrdinaryRepo is the repository the row's own whole read repairs, as the subject read
			// fills it (ciOrdinaryRepo): the parent, for a row kept under it with no read_via.
			pull := checkkit.NewCheckStatePullRequestForTest(core.CheckStatePullRequestFieldsForTest{
				Number: 70, RowRepo: matrixParent, WholeRead: apitest.EachHeadH1, OrdinaryRepo: matrixParent,
			})
			_, _, whole, err := apiMoveDelivery.CheckStatesListenerCIAtForTest(t.Context(), records, checkkit.CheckStateHead{
				Repo: matrixFork, Sha: apitest.EachHeadH1, Checks: []displaymodel.CheckBlock{parentScoped, forkScoped},
				PullRequests: []checkkit.CheckStatePullRequestForTest{*pull},
			})
			if err != nil {
				t.Fatalf("the second settle's read at %.7s: %v", apitest.EachHeadH1, err)
			}
			row70 := *apiMoveDelivery.NewCheckStatePRRowForTest(apiMoveDelivery.CheckStatePRRowFieldsForTest{Repo: matrixParent, Number: 70})
			cleared := apiMoveDelivery.CiWholeReadsClearsForTest(&whole, row70)
			if cleared != row.cleared {
				t.Errorf("the second settle clears the standing request of %+v: %v, want %v (whole reads %+v)", row70, cleared, row.cleared, whole)
			}
		})
	}
}
