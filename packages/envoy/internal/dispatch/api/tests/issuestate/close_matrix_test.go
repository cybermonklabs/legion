//go:build testhooks

package issuestate_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type closePath string

const (
	closeByPatch        closePath = "patch"
	closeByStatusChange closePath = "status_change"
	closeByDryRun       closePath = "dry_run"
	closeByState        closePath = "state"
	closeByVerifiedPost closePath = "verified_post"
)

var closePaths = []closePath{closeByPatch, closeByStatusChange, closeByDryRun, closeByState}

type closeWant struct {
	status        int
	code          string
	names         []string
	thenRetry     bool
	oneAttempt    bool
	everyAttempt  bool
	confirmations int64
}

var (
	closeTaken       = closeWant{status: http.StatusOK}
	closeRetried     = closeWant{status: http.StatusOK, thenRetry: true}
	closeChanged     = closeWant{status: http.StatusServiceUnavailable, code: "ISSUE_CHECKS_CHANGED", names: []string{"Retry the close"}}
	closeInputsMoved = closeWant{status: http.StatusServiceUnavailable, code: "ISSUE_CHECKS_CHANGED",
		names: []string{"the inputs to its Verification checks changed while Dispatch read them"}}
	closeUnconfirmed = closeWant{status: http.StatusServiceUnavailable, code: "ISSUE_CHECKS_CHANGED",
		names: []string{"Dispatch could not confirm its Verification check answers against stored state"}}
	closeMoved = closeWant{status: http.StatusConflict, code: "ISSUE_CLOSE_BASIS_CHANGED",
		names: []string{"https://github.com/acme/tools/pull/71", "k9 (no, no_result)"}}
	closeEditRefused = closeWant{status: http.StatusBadRequest, code: "STATUS_CHANGE_INPUT", names: []string{"require dry_run"}}
	closeParentLoop  = closeWant{status: http.StatusConflict, code: "PARENT_INPUT", names: []string{"would create a cycle"}}
)

func closeNotPassing(names ...string) closeWant {
	return closeWant{status: http.StatusConflict, code: apitest.CloseCheckNotPassing, names: names}
}

func closeUnreadable(names ...string) closeWant {
	return closeWant{status: http.StatusServiceUnavailable, code: apitest.CloseCheckUnreadable, names: names}
}

func (w closeWant) atOnce() closeWant {
	w.oneAttempt = true
	return w
}

func (w closeWant) inEveryAttempt() closeWant {
	w.everyAttempt = true
	return w
}

func (w closeWant) confirmedIn(confirmations int64) closeWant {
	w.confirmations = confirmations
	return w
}

// closeAttempts is how many times path reads an issue whose every read goes stale.
func closeAttempts(path closePath) int64 {
	if path == closeByStatusChange {
		return 1 + core.CloseCheckAttempts
	}
	return core.CloseCheckAttempts
}

func onEveryPath(want closeWant) map[closePath]closeWant {
	return byPath(want, want, want)
}

func byPath(patch, statusChange, dryRun closeWant) map[closePath]closeWant {
	return map[closePath]closeWant{closeByPatch: patch, closeByStatusChange: statusChange, closeByDryRun: dryRun}
}

type closeRig struct {
	handler         http.Handler
	database        *store.Store
	served          *api.ServerForTest
	issue           string
	fields          map[string]any
	sent            func() int
	repositoryReads func(repo string) int
	finish          func()
	check           func(t *testing.T, path closePath, answer *httptest.ResponseRecorder)
}

func (rig closeRig) close(t *testing.T, path closePath) *httptest.ResponseRecorder {
	t.Helper()
	fields := map[string]any{"status": "done"}
	maps.Copy(fields, rig.fields)
	switch path {
	case closeByPatch:
		return apitest.DispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+rig.issue, fields, "alice")
	case closeByState:
		return apitest.DispatchRequest(t, rig.handler, http.MethodPut, apitest.IssueStatePath(rig.issue), map[string]any{"state": "done"}, "alice")
	case closeByDryRun:
		fields["dry_run"] = true
	}
	return apitest.DispatchRequest(t, rig.handler, http.MethodPost, apitest.LegionStatusChangePath(rig.issue), fields, "alice")
}

type closeCase struct {
	name  string
	want  map[closePath]closeWant
	build func(t *testing.T, path closePath) closeRig
}

type closeRow struct {
	row   string
	cases []closeCase
}

// The close matrix: each row is an input the close's recomputation must answer, run on each of the
// PATCH, the status change, its dry run and the state PUT that one of its cases names an answer for. Each case
// asserts the answer of each path it names, the issue's status after it, that no confirmation asks
// GitHub anything, and that a dry run confirms nothing. Each part runs every closeMatrixParts-th row.
// If this test fails because it is brittle, delete it.
func TestTheCloseMatrixPart1(t *testing.T) {
	t.Parallel()
	runCloseMatrixPart(t, 1)
}

func TestTheCloseMatrixPart2(t *testing.T) {
	t.Parallel()
	runCloseMatrixPart(t, 2)
}

func TestTheCloseMatrixPart3(t *testing.T) {
	t.Parallel()
	runCloseMatrixPart(t, 3)
}

func TestTheCloseMatrixPart4(t *testing.T) {
	t.Parallel()
	runCloseMatrixPart(t, 4)
}

func TestTheCloseMatrixPart5(t *testing.T) {
	t.Parallel()
	runCloseMatrixPart(t, 5)
}

func TestTheCloseMatrixPart6(t *testing.T) {
	t.Parallel()
	runCloseMatrixPart(t, 6)
}

func TestTheCloseMatrixPart7(t *testing.T) {
	t.Parallel()
	runCloseMatrixPart(t, 7)
}

func TestTheCloseMatrixPart8(t *testing.T) {
	t.Parallel()
	runCloseMatrixPart(t, 8)
}

func TestTheCloseMatrixPart9(t *testing.T) {
	t.Parallel()
	runCloseMatrixPart(t, 9)
}

const closeMatrixParts = 9

func runCloseMatrixPart(t *testing.T, part int) {
	t.Helper()
	for index, row := range closeMatrixRows() {
		if index%closeMatrixParts != part-1 {
			continue
		}
		t.Run(row.row, func(t *testing.T) {
			t.Parallel()
			for _, c := range row.cases {
				for _, path := range closePaths {
					want, held := c.want[path]
					if !held {
						continue
					}
					name := string(path)
					if c.name != "" {
						name = c.name + "/" + name
					}
					t.Run(name, func(t *testing.T) {
						t.Parallel()
						runCloseCase(t, c, path, want)
					})
				}
			}
		})
	}
}

func runCloseCase(t *testing.T, c closeCase, path closePath, want closeWant) {
	t.Helper()
	rig := c.build(t, path)
	if rig.finish != nil {
		defer rig.finish()
	}
	var confirmations, asked atomic.Int64
	inner := (*api.ServerCloseConfirmingForTest(rig.served))
	(*api.ServerCloseConfirmingForTest(rig.served)) = func(ctx context.Context, key string) func() {
		var done func()
		if inner != nil {
			done = inner(ctx, key)
		}
		confirmations.Add(1)
		before := rig.sent()
		return func() {
			asked.Add(int64(rig.sent() - before))
			if done != nil {
				done()
			}
		}
	}
	status := closeMatrixStatus(t, rig.database, rig.issue)
	answer := rig.close(t, path)
	if want.thenRetry && path == closeByPatch && answer.Code == http.StatusServiceUnavailable {
		apitest.CloseCheckRefusal(t, answer, closeChanged.status, closeChanged.code, closeChanged.names...)
		apitest.CloseCheckStatus(t, rig.database, rig.issue, status, false)
		answer = rig.close(t, path)
	}
	if got := asked.Load(); got != 0 {
		t.Errorf("the close's confirmations asked GitHub %d times, want none", got)
	}
	if want.status == http.StatusOK {
		apitest.RequireTaken(t, "the close on the "+string(path), answer, http.StatusOK)
	} else {
		apitest.CloseCheckRefusal(t, answer, want.status, want.code, want.names...)
		if (path == closeByStatusChange || path == closeByDryRun) && want.status == http.StatusConflict {
			closeCheckNoChanges(t, answer)
		}
	}
	if want.status == http.StatusOK && path != closeByDryRun {
		apitest.CloseCheckStatus(t, rig.database, rig.issue, "done", true)
	} else {
		apitest.CloseCheckStatus(t, rig.database, rig.issue, status, false)
	}
	wantConfirmations := want.confirmations
	if want.oneAttempt {
		wantConfirmations = 1
		if path == closeByStatusChange {
			wantConfirmations++
		}
	}
	if want.everyAttempt {
		wantConfirmations = closeAttempts(path)
	}
	if path == closeByDryRun {
		wantConfirmations = 0
	}
	if got := confirmations.Load(); got != wantConfirmations && (wantConfirmations != 0 || path == closeByDryRun) {
		t.Errorf("the close confirmed %d reads, want %d", got, wantConfirmations)
	}
	if rig.check != nil {
		rig.check(t, path, answer)
	}
}

func closeMatrixStatus(t *testing.T, database *store.Store, issue string) string {
	t.Helper()
	var status string
	if err := database.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, issue).Scan(&status); err != nil {
		t.Fatalf("read the status of %s: %v", issue, err)
	}
	return status
}

func closeMatrixRows() []closeRow {
	return []closeRow{
		{"R1-1", []closeCase{
			closeRequiredHeadsCase("store_fails", true, false, true, byPath(closeUnconfirmed, closeUnconfirmed, closeTaken)),
			closeRequiredHeadsCase("held_claim", false, true, true, byPath(closeChanged, closeChanged, closeTaken)),
			closeRequiredHeadsCase("github_names_none", true, false, false, onEveryPath(closeNotPassing("k1 (no, fail)"))),
		}},
		{"R1-2", []closeCase{{want: byPath(closeChanged, closeChanged, closeTaken), build: closeBranchFromAnswerRig}}},
		{"R1-3", []closeCase{{want: byPath(closeChanged.inEveryAttempt(), closeChanged.inEveryAttempt(), closeTaken), build: closeOneSnapshotRig}}},
		{"R1-4", []closeCase{{want: byPath(closeNotPassing("k1 (no, no_result)"), closeNotPassing("k1 (no, no_result)"), closeTaken), build: closeRefreshedLandingRig}}},
		{"R1-5", []closeCase{{want: byPath(closeMoved, closeEditRefused, closeTaken), build: closeOwnPatchLinkRig}}},
		{"R1-6", []closeCase{
			{want: onEveryPath(closeTaken.atOnce()), build: closeHeldOtherIssueRig(true, "pass")},
			{name: "refused", want: onEveryPath(closeNotPassing("k1 (no, fail)").confirmedIn(1)), build: closeHeldOtherIssueRig(true, "fail")},
			{name: "refused_unscoped", want: onEveryPath(closeNotPassing("k1 (no, fail)").confirmedIn(1)), build: closeHeldOtherIssueRig(false, "fail")},
		}},
		{"R1-7", []closeCase{{want: onEveryPath(closeTaken), build: closeSpelledLandingRig}}},
		{"R2-N1", closeStoredPlacementCases()},
		{"R2-N2", []closeCase{{want: byPath(closeTaken, closeEditRefused, closeTaken), build: closeRemoveOnlyMergeRig}}},
		{"R2-N3", closeRequestLocalHeadCases()},
		{"D2a", []closeCase{
			{name: "newly_linked_merge_stored", want: byPath(closeMoved, closeEditRefused, closeTaken), build: closeSameLinksRig(false)},
			{name: "newly_linked_merge_unread", want: byPath(closeMoved, closeEditRefused, closeTaken), build: closeSameLinksRig(true)},
			{name: "newly_linked_merge_lookup_fails", want: byPath(closeUnconfirmed.inEveryAttempt(), closeEditRefused, closeTaken), build: closeNewLinkLookupFailsRig},
		}},
		{"D2b", []closeCase{{name: "a_linked_basis_no_result_rests_on", want: byPath(closeTaken, closeEditRefused, closeTaken), build: closeUnusedLinkedBasisRig}}},
		{"R3-1", []closeCase{{want: onEveryPath(closeTaken.atOnce()), build: closeSoleMergeTimeRig}}},
		{"R3-2a-p", []closeCase{{want: byPath(closeChanged, closeChanged, closeTaken), build: closeParentPlacedFailRig}}},
		{"R3-2a-b", []closeCase{
			{want: byPath(closeNotPassing("k1 (unknown, pass_and_fail)"), closeNotPassing("k1 (unknown, pass_and_fail)"), closeTaken), build: closeLinkedBranchTurnsRig(true)},
			{name: "hold_unstored", want: byPath(closeNotPassing("k1 (unknown, pass_and_fail)"), closeNotPassing("k1 (unknown, pass_and_fail)"), closeTaken), build: closeLinkedBranchTurnsRig(false)},
		}},
		{"R3-2b", []closeCase{{want: onEveryPath(closeTaken.atOnce()), build: closeScopedRoutingRig}}},
		{"R3-2c-200", []closeCase{
			{name: "held_claim", want: byPath(closeChanged, closeChanged, closeTaken), build: closeLiveParentPlacementRig(false)},
			{name: "store_fails", want: byPath(closeChanged, closeChanged, closeTaken), build: closeLiveParentPlacementRig(true)},
		}},
		{"R3-2c-503", []closeCase{{want: onEveryPath(closeTaken.atOnce()), build: closeLiveUnseenBranchRig}}},
		{"R3-3", []closeCase{{want: byPath(closeNotPassing("k1 (no"), closeNotPassing("k1 (no"), closeTaken), build: closeRepositoryMovesRig(false)}}},
		{"R3-3r", []closeCase{{want: onEveryPath(closeTaken), build: closeRepositoryMovesRig(true)}}},
		{"R3-4", []closeCase{{want: byPath(closeTaken, closeEditRefused, closeTaken), build: closeHeldLinkProposedRig}}},
		{"R3-5b", []closeCase{{want: byPath(closeChanged, closeChanged, closeTaken), build: closeLinkedHeldRig}}},
		{"RT-3", []closeCase{
			{name: "after_merge", want: byPath(closeNotPassing("k9 (no"), closeNotPassing("k9 (no"), closeTaken), build: closeConsumedRefreshRig(core.CheckWhenAfterMergeForTest, false)},
			{name: "default_branch", want: byPath(closeNotPassing("k9 (no"), closeNotPassing("k9 (no"), closeTaken), build: closeConsumedRefreshRig(core.CheckWhenDefaultBranchForTest, false)},
			{name: "proposed_repository/after_merge", want: byPath(closeNotPassing("k9 (no"), closeEditRefused, closeTaken), build: closeConsumedRefreshRig(core.CheckWhenAfterMergeForTest, true)},
			{name: "proposed_repository/default_branch", want: byPath(closeNotPassing("k9 (no"), closeEditRefused, closeTaken), build: closeConsumedRefreshRig(core.CheckWhenDefaultBranchForTest, true)},
		}},
		{"V17-a", closeLandingCases(closeLandings{side: true, landings: 3}, onEveryPath(closeTaken.atOnce()))},
		{"V17-b", closeLandingCases(closeLandings{landings: 1, cached: 1}, onEveryPath(closeTaken))},
		{"V17-c", closeLandingCases(closeLandings{landings: 2, cached: 2}, onEveryPath(closeTaken))},
		{"V17-d", closeLandingCases(closeLandings{landings: 3, preSeed: true}, onEveryPath(closeTaken.atOnce()))},
		{"V17-e", closeLandingCases(closeLandings{landings: 3, older: true, noAncestry: true}, onEveryPath(closeTaken.atOnce()))},
		{"V17-f", closeLandingCases(closeLandings{landings: 3}, byPath(closeRetried, closeTaken.confirmedIn(5), closeTaken))},
		{"V17-g", []closeCase{closeHeadExclusionCase("unrelated_held_claim", onEveryPath(closeTaken.atOnce()))}},
		{"OB-1", []closeCase{{want: onEveryPath(closeTaken.atOnce()), build: closeOptionBRig(closeHeld, closeHoldsYes)}}},
		{"OB-2", []closeCase{{want: byPath(closeChanged, closeChanged, closeTaken), build: closeOptionBRig(closeHeld, closeHoldsNo)}}},
		{"OB-3", []closeCase{{want: onEveryPath(closeTaken.atOnce()), build: closeOptionBRig(closeStoreFails, closeHoldsYes)}}},
		{"OB-4", []closeCase{{want: byPath(closeChanged, closeChanged, closeTaken), build: closeOptionBRig(closeStoreFails, closeHoldsNo)}}},
		{"O2-a", []closeCase{
			{name: "y_passes", want: onEveryPath(closeTaken.atOnce()), build: closeCIFillRig("success")},
			{name: "y_fails", want: byPath(closeChanged, closeChanged, closeTaken), build: closeCIFillRig("failure")},
		}},
		{"O2-b", []closeCase{
			{name: "y_passes", want: onEveryPath(closeTaken.atOnce()), build: closeOptionBRig(closeHeld, closeHoldsUnstoredYes)},
			{name: "y_fails", want: byPath(closeChanged, closeChanged, closeTaken), build: closeOptionBRig(closeHeld, closeHoldsUnstoredNo)},
		}},
		{"O2-c", []closeCase{
			{name: "y_passes", want: onEveryPath(closeTaken.atOnce()), build: closeParentDefaultBranchFillRig(true)},
			{name: "y_fails", want: byPath(closeChanged, closeChanged, closeTaken), build: closeParentDefaultBranchFillRig(false)},
		}},
		{"O2-d", []closeCase{
			{name: "parent_readable", want: onEveryPath(closeTaken.atOnce()), build: closeStoredOnlyRepositoryRig(true)},
			{name: "parent_unseen", want: byPath(closeNotPassing("k2 (unknown, not_placed)"), closeNotPassing("k2 (unknown, not_placed)"), closeTaken), build: closeStoredOnlyRepositoryRig(false)},
		}},
		{"O1-c", []closeCase{closeRequiredHeadsCase("stored_move", false, false, true, onEveryPath(closeTaken))}},
		{"O1-d", []closeCase{{want: onEveryPath(closeTaken.atOnce()), build: closeColdDefaultBranchRig}}},
		{"A2-r", []closeCase{{want: onEveryPath(closeNotPassing("k1 (no, fail)")), build: closeLiveRefusesRig}}},
		{"MP-S", []closeCase{{want: onEveryPath(closeTaken.atOnce()), build: closeStoredMergePresenceRig}}},
		{"MP-C", []closeCase{{want: byPath(closeNotPassing("k1 (no"), closeNotPassing("k1 (no"), closeTaken), build: closeLinkedMergeLandsRig}}},
		{"MP-A", closeNoMergeCases()},
		{"LR-S", []closeCase{{want: onEveryPath(closeTaken.atOnce()), build: closeStoredLinkedRig}}},
		{"LR-C'", []closeCase{
			{name: "a_linked_open_pull_request_adds_a_head", want: byPath(closeNotPassing("k1 (no"), closeNotPassing("k1 (no"), closeTaken), build: closeLinkAddedRig},
			{name: "a_linked_merge_read_through_another_repository_adds_no_head", want: byPath(closeNotPassing("k1 (no"), closeNotPassing("k1 (no"), closeTaken), build: closeLinkedMergeWithoutHeadRig},
		}},
		{"PB-1", []closeCase{
			{name: "a_hold_no_answer_uses", want: byPath(closeRetried.confirmedIn(4), closeEditRefused, closeTaken), build: closeProposedHoldMissRig},
			{name: "a_linked_merge_no_answer_uses", want: byPath(closeRetried.confirmedIn(4), closeEditRefused, closeTaken), build: closeProposedLinkedMissRig},
		}},
		{"RF-1", []closeCase{
			{name: "turns_before_the_write", want: byPath(closeTaken.confirmedIn(2), closeTaken.confirmedIn(4), closeNotPassing("k9 (no, no_result)")), build: closeRefusedBranchRig(true)},
			{name: "stays", want: onEveryPath(closeNotPassing("k9 (no, no_result)").confirmedIn(1)), build: closeRefusedBranchRig(false)},
		}},
		{"RF-2", closeRefusedUnstoredCases()},
		{"LR-A", []closeCase{{want: onEveryPath(closeTaken.atOnce()), build: closeAbsentLinkRig}}},
		{"P-LOOP", []closeCase{{want: byPath(closeParentLoop, closeEditRefused, closeTaken), build: closeOwnChildParentRig}}},
		{"G-1", []closeCase{{want: onEveryPath(closeTaken.atOnce()), build: closeLiveDeployRig(false)}}},
		{"G-2", []closeCase{{want: byPath(closeNotPassing("k1"), closeNotPassing("k1"), closeTaken), build: closeLiveDeployRig(true)}}},
		{"G-3", []closeCase{{want: byPath(closeChanged, closeChanged, closeTaken), build: closeUnorderedHeldRig}}},
		{"G-4", []closeCase{
			{name: "newest_passes", want: onEveryPath(closeTaken), build: closeMergeTimeMovesRig(true)},
			{name: "newest_fails", want: byPath(closeNotPassing("k1 (no"), closeNotPassing("k1 (no"), closeTaken), build: closeMergeTimeMovesRig(false)},
		}},
		{"G-5", []closeCase{{want: byPath(closeChanged, closeChanged, closeTaken), build: closeOptionBRig(closeHeld, closeHoldsNo)}}},
		{"G-6", []closeCase{
			{name: "stored_landing_fails", want: byPath(closeChanged, closeChanged, closeTaken), build: closeHeldLandingRig(false)},
			{name: "stored_landing_passes", want: onEveryPath(closeTaken), build: closeHeldLandingRig(true)},
		}},
		{"G-7", []closeCase{
			{name: "stored_run_passes", want: onEveryPath(closeTaken.atOnce()), build: closeStoredCIRig},
			{name: "both_reads_fail", want: onEveryPath(closeUnreadable("k1 (unknown, read_failed)")), build: closeCIRefusalRig(false)},
			{name: "one_read_fails_and_one_run_fails", want: onEveryPath(closeNotPassing("k1 (no)")), build: closeCIRefusalRig(true)},
		}},
		{"G-8", []closeCase{
			{name: "changed", want: byPath(closeChanged.inEveryAttempt(), closeChanged.inEveryAttempt(), closeTaken), build: closeExcludedHeadRig(closeEveryWindow)},
			{name: "changed_in_three_windows", want: byPath(closeChanged.inEveryAttempt(), closeTaken.confirmedIn(5), closeTaken), build: closeExcludedHeadRig(3)},
			{name: "unchanged", want: onEveryPath(closeTaken.atOnce()), build: closeExcludedHeadRig(0)},
		}},
		{"G-9", []closeCase{
			{name: "after_merge", want: byPath(closeNotPassing("k9 (no, no_result)"), closeNotPassing("k9 (no, no_result)"), closeTaken), build: closeRequiredLandingRig(core.CheckWhenAfterMergeForTest)},
			{name: "default_branch", want: byPath(closeNotPassing("k9 (no, no_result)"), closeNotPassing("k9 (no, no_result)"), closeTaken), build: closeRequiredLandingRig(core.CheckWhenDefaultBranchForTest)},
		}},
		{"G-10", closeReadViaSelectionCases()},
		{"G-11", []closeCase{{want: byPath(closeNotPassing("k9"), closeNotPassing("k9"), closeTaken), build: closeChangedBranchRig}}},
		{"G-12", []closeCase{{want: onEveryPath(closeTaken.atOnce()), build: closeLearnedBranchRig}}},
		{"G-13", []closeCase{
			{name: "after_merge", want: onEveryPath(closeTaken.atOnce()), build: closeUnstoredAncestryRig(core.CheckWhenAfterMergeForTest)},
			{name: "default_branch", want: onEveryPath(closeTaken.atOnce()), build: closeUnstoredAncestryRig(core.CheckWhenDefaultBranchForTest)},
		}},
		{"G-14", []closeCase{
			{name: "store_fails", want: onEveryPath(closeTaken.atOnce()), build: closeUnusedRequestFactRig(true, true)},
			{name: "stored", want: onEveryPath(closeTaken.atOnce()), build: closeUnusedRequestFactRig(false, true)},
			{name: "needed_store_fails", want: byPath(closeChanged, closeChanged, closeTaken), build: closeUnusedRequestFactRig(true, false)},
		}},
		{"G-15", []closeCase{{want: byPath(closeInputsMoved, closeInputsMoved, closeTaken), build: closeInputsMoveRig}}},
		{"G-16", []closeCase{
			closeHeadExclusionCase("stored", onEveryPath(closeTaken.atOnce())),
			closeHeadExclusionCase("store_fails", byPath(closeChanged, closeChanged, closeTaken)),
			closeHeadExclusionCase("held_claim", byPath(closeChanged, closeChanged, closeTaken)),
			closeHeadExclusionCase("absent_stored", onEveryPath(closeTaken.atOnce())),
			closeHeadExclusionCase("absent_store_fails", onEveryPath(closeTaken.atOnce())),
			closeHeadExclusionCase("absent_held_claim", onEveryPath(closeTaken.atOnce())),
			closeHeadExclusionCase("absent_empty_answer", onEveryPath(closeTaken.atOnce())),
		}},
		{"J-1a", []closeCase{{want: onEveryPath(closeTaken), build: closeUnknownOlderAncestryRig}}},
		{"J-1b", []closeCase{{want: byPath(closeTaken, closeEditRefused, closeTaken), build: closeUnseenLinkedRepositoryRig}}},
		{"J-1c", []closeCase{
			{want: byPath(closeChanged, closeChanged, closeTaken), build: closeUnreadSuiteRig},
			{name: "same_head_merged_on_github", want: byPath(closeChanged, closeChanged, closeTaken), build: closeSameCIHeadOtherPullsRig},
		}},
		{"J-2", []closeCase{
			{name: "five_unrelated_landings", want: onEveryPath(closeTaken), build: closeUnwalkedStoredBranchRig(5)},
			{name: "thirteen_unrelated_landings", want: onEveryPath(closeTaken), build: closeUnwalkedStoredBranchRig(13)},
			{name: "stored_chain_behind_unrelated", want: onEveryPath(closeTaken.atOnce()), build: closeStoredChainRig(2, 6)},
		}},
		{"J-3b", []closeCase{
			{name: "fail_before_snapshot", want: byPath(closeNotPassing("k1 (unknown, pass_and_fail)"), closeNotPassing("k1 (unknown, pass_and_fail)"), closeTaken), build: closeFailBeforeSnapshotRig},
			{name: "own_refresh_leaves_no_merge", want: byPath(closeTaken, closeTaken, closeNotPassing("k1 (no, no_result)")), build: closeRecreditedMergeRig},
		}},
		{"J-4", []closeCase{
			closeGroupCase("held_claim", true, map[closePath]closeWant{closeByStatusChange: closeChanged}),
			closeGroupCase("stored_move", false, map[closePath]closeWant{closeByStatusChange: closeTaken}),
		}},
		{"J-5", []closeCase{{want: onEveryPath(closeTaken.atOnce()), build: closeCIFetchedOnceRig}}},
	}
}
