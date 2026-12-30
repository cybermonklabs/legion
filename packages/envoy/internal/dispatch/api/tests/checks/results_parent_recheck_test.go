//go:build testhooks

package checks_test

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

func parentPullNamingNoIssue(number int, head string) string {
	baseID, pullID := apitest.TestPullIDs(parityParentRepo, number)
	return fmt.Sprintf(`[{"id":%d,"number":%d,"title":"Tidy the popup","body":"","html_url":"https://github.com/%s/pull/%d",
		"state":"open","merged":false,"updated_at":"2026-12-10T05:13:17Z",
		"head":{"ref":"fix","sha":%q,"repo":{"id":%d,"full_name":%q}},"base":{"ref":"main","repo":{"id":%d,"full_name":%q}}}]`,
		pullID, number, parityParentRepo, number, head, apitest.TestRepositoryIDOf(parityRepo), parityRepo, baseID, parityParentRepo)
}

func writeIncompleteParentHistory(t *testing.T, rig *diagnosticsRig, installed bool, by string) (string, time.Time) {
	t.Helper()
	pool := rig.stack.rig.Database.Pool
	rig.stack.github.namesParentPulls(unheadedCommit, parentPullNamingNoIssue(22415, unheadedCommit))
	history := messagesKey(parityParentRepo, 22415)
	rig.github.Answer(history, discoveryServerError)
	rowRepo := parityParentRepo
	if installed {
		rowRepo = parityRepo
		rig.github.Answer(parityInstallation+" of "+parityParentRepo, discoveryAnsweredJSON(map[string]any{
			"id": 78, "app_slug": "dispatch-test", "permissions": map[string]string{"contents": "read", "pull_requests": "read"},
		}))
	}
	at, before := rig.clock.Now(), rig.github.Snapshot()
	writeStoredCommitPulls(t, rig, by)
	asked := rig.github.Since(before)
	wantAsked(t, asked, pullsKey(parityRepo, unheadedCommit), 1)
	if asked[history] == 0 {
		t.Fatalf("the writer asked no history of the parent: %v", asked)
	}
	var readVia *string
	var complete bool
	if err := pool.QueryRow(t.Context(), `select read_via, attribution_complete from pull_request_heads
		where repo = $1 and number = 22415`, rowRepo).Scan(&readVia, &complete); err != nil {
		t.Fatalf("read the writer's row of %s#22415: %v", rowRepo, err)
	}
	if complete || installed && readVia != nil || !installed && (readVia == nil || *readVia != parityRepo) {
		t.Fatalf("the writer stored %s#22415 read via %v, complete %v, parent installed %t", rowRepo, readVia, complete, installed)
	}
	return rowRepo, at
}

func incompleteParentHistoryCause(rowRepo string) causeWant {
	return causeWant{dependencyStoredHeads, map[string]any{
		"repo": rowRepo, "number": float64(22415), "commit": unheadedCommit,
	}, "incomplete"}
}

// TestAParentPullRequestsFailedHistoryBesideAPassingHeadLeavesTheCheckNotKnown checks that the
// pass at #41 can stand once the incomplete parent row is settled as unrelated.
func TestAParentPullRequestsFailedHistoryBesideAPassingHeadLeavesTheCheckNotKnown(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	head := fmt.Sprintf("pull request 41 at %.7s", apitest.HeadCommit)
	for _, installed := range []bool{false, true} {
		t.Run(fmt.Sprintf("parent-installed=%t", installed), func(t *testing.T) {
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig := newDiagnosticsRig(t, appKey, "PRR", nil)
				rig.Upload(t, parityBeforeMergeCheck)
				storeParityHead(t, rig.stack.rig.Database, 41, apitest.HeadCommit, rig.issue, rig.clock.Now().Add(-time.Hour))
				rig.Record(t, passAtHead, "k1", "pass", apitest.HeadCommit)
				recordDiagnosticKeyless(t, rig, passAtUnheaded, "k1", unheadedCommit)
				const writer = "the writer of the incomplete parent history"
				rowRepo, at := writeIncompleteParentHistory(t, rig, installed, writer)
				read, id, lines := readLoggedWithoutGitHub(t, rig, caller, "the read of the stored parent history")
				wantPass(t, read, "k1", notKnownPass, head+": yes")
				rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
				wantEarlier(t, lines, id, incompleteParentHistoryCause(rowRepo), earlierAt(writer, at, "500"))

				if _, err := rig.stack.rig.Database.Pool.Exec(t.Context(), `update pull_request_heads
					set attribution_complete = true, attribution_source = 'branch'
					where repo = $1 and number = 22415`, rowRepo); err != nil {
					t.Fatal(err)
				}
				settled, id, lines := readLoggedWithoutGitHub(t, rig, caller, "the read after the history is settled")
				wantPass(t, settled, "k1", "yes", head+": yes")
				if causes := causeLines(lines, id, incompleteParentHistoryCause(rowRepo)); len(causes) != 0 {
					t.Errorf("the settled parent still contributes causes: %v", causes)
				}
			})
		})
	}
}

func TestAStoredInstalledParentHistoryKeepsItsForkKeyedRow(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "JIP", nil)
		rig.Upload(t, parityBeforeMergeCheck)
		recordDiagnosticKeyless(t, rig, passAtUnheaded, "k1", unheadedCommit)
		const writer = "the writer that read the installed parent"
		_, at := writeIncompleteParentHistory(t, rig, true, writer)
		read, id, lines := readLoggedWithoutGitHub(t, rig, caller, "the read of the fork-keyed parent history")
		rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
		wantEarlier(t, lines, id, incompleteParentHistoryCause(parityRepo), earlierAt(writer, at, "500"))
		var complete bool
		if err := rig.stack.rig.Database.Pool.QueryRow(t.Context(),
			`select attribution_complete from pull_request_heads where repo = $1 and number = 22415`,
			parityRepo).Scan(&complete); err != nil || complete {
			t.Fatalf("the fork-keyed row after the results read is complete=%t, error=%v; want incomplete", complete, err)
		}
	})
}

// TestAStoredIncompleteParentRowNamesItsOwnRepository checks which repository a second Dispatch
// names for a parent row read through the fork.
func TestAStoredIncompleteParentRowNamesItsOwnRepository(t *testing.T) {
	t.Parallel()
	first := newDiagnosticsRig(t, apitest.FixtureAppPEM(t), "PRS", nil)
	first.Upload(t, parityBeforeMergeCheck)
	storeParityHead(t, first.stack.rig.Database, 41, apitest.HeadCommit, first.issue, first.clock.Now().Add(-time.Hour))
	first.Record(t, passAtHead, "k1", "pass", apitest.HeadCommit)
	recordDiagnosticKeyless(t, first, passAtUnheaded, "k1", unheadedCommit)
	const writer = "the writer on the first Dispatch"
	_, at := writeIncompleteParentHistory(t, first, false, writer)
	settleAndQuiesce(t, first.stack.rig, first.stack.documentClock)
	second := first.beside(t)
	first.clock.advance(time.Minute)
	read, id, lines := readLoggedWithoutGitHub(t, second, discoveryWriter, "the second Dispatch's read")
	wantNotKnown(t, read, "k1")
	wantEarlier(t, lines, id, incompleteParentHistoryCause(parityParentRepo), earlierAt(writer, at, "500"))
	for _, dependency := range []string{dependencyHistory, dependencyStoredHeads} {
		if forked := causeLines(lines, id, causeWant{dependency, map[string]any{"repo": parityRepo, "number": float64(22415)}, ""}); len(forked) > 0 {
			t.Errorf("the second read names the parent's pull request 22415 under the fork %s: %v", parityRepo, forked)
		}
	}
}

// TestAStoredReadKeepsBothAnIncompleteHeadAndAFailedCommitLookup checks that both failures
// reach the answer when only the first commit has a stored pull request row.
func TestAStoredReadKeepsBothAnIncompleteHeadAndAFailedCommitLookup(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "JPHFAIL", nil)
		rig.Upload(t, parityBeforeMergeCheck)
		recordDiagnosticKeyless(t, rig, passAtUnheaded, "k1", unheadedCommit)
		recordDiagnosticKeyless(t, rig, passAtSecond, "k1", secondUnheadedCommit)
		pool := rig.stack.rig.Database.Pool
		const by = "the earlier discovery writer"
		rig.namesUnattributedPull()
		rig.github.Answer(messagesKey(parityRepo, 62), discoveryBadGateway)
		at := rig.clock.Now()
		writeStoredCommitPulls(t, rig, by)
		fact := delivery.MissingFact{Kind: delivery.FactCommitPulls, Repo: parityRepo, Commit: secondUnheadedCommit}
		if err := delivery.StoreUnread(t.Context(), pool, fact, delivery.UnreadReadFailed, by,
			errors.New("the parent installation lookup failed")); err != nil {
			t.Fatal(err)
		}
		var failedAt time.Time
		if err := pool.QueryRow(t.Context(), `select failed_at from commit_pull_coverage where repo = $1 and sha = $2`,
			parityRepo, secondUnheadedCommit).Scan(&failedAt); err != nil {
			t.Fatal(err)
		}
		read, id, lines := readLoggedWithoutGitHub(t, rig, caller, "the read of the discovery writer's two stored failures")
		rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
		rig.wantStands(t, read, "k1", passAtSecond, notKnownResult)
		history := ownIncompleteHistoryCause()
		lookup := causeWant{dependencyCommitPulls, map[string]any{"repo": parityRepo, "commit": secondUnheadedCommit}, ""}
		wantEarlier(t, lines, id, history, earlierAt(by, at, "502"))
		wantEarlier(t, lines, id, lookup, earlierAt(by, failedAt, "installation lookup failed"))
		wantCauseOnceFor(t, lines, id, history, "k1")
		wantCauseOnceFor(t, lines, id, lookup, "k1")
	})
}

func writeStoredCommitPulls(t *testing.T, rig *diagnosticsRig, by string) {
	t.Helper()
	ctx := delivery.WithReadID(t.Context(), by)
	deps := rig.stack.rig.Deps
	now := rig.clock.Now()
	written, atHead, err := deps.Attributor.ReadThroughCommitPulls(ctx, deps.Store.Pool, deps.ResultsGitHubForAPI(), deps.Events,
		parityRepo, unheadedCommit, now)
	if err != nil || written != 1 || !atHead {
		t.Fatalf("the writer answered %d rows, at head %t, error %v; want one row at %.7s", written, atHead, err, unheadedCommit)
	}
	if err := delivery.RecordCommitPullCoverage(ctx, deps.Store.Pool, parityRepo, unheadedCommit, "read", now); err != nil {
		t.Fatalf("record coverage of %.7s: %v", unheadedCommit, err)
	}
}

func ownIncompleteHistoryCause() causeWant {
	return causeWant{dependencyStoredHeads, map[string]any{
		"repo": parityRepo, "number": float64(62), "commit": unheadedCommit,
	}, "incomplete"}
}

func TestANewerStoredIncompleteHistoryKeepsAnOlderIncompleteParentsCause(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	for _, resolved := range []bool{false, true} {
		t.Run(fmt.Sprintf("stored-parent-resolved=%t", resolved), func(t *testing.T) {
			forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
				rig := newDiagnosticsRig(t, appKey, "MIXHIST", nil)
				rig.Upload(t, parityBeforeMergeCheck)
				recordDiagnosticKeyless(t, rig, passAtUnheaded, "k1", unheadedCommit)
				const olderBy, newerBy = "the writer that read the parent", "the writer that read the fork"
				_, olderAt := writeIncompleteParentHistory(t, rig, false, olderBy)
				rig.clock.advance(time.Minute)
				rig.namesUnattributedPull()
				rig.github.Answer(messagesKey(parityRepo, 62), discoveryBadGateway)
				newerAt := rig.clock.Now()
				writeStoredCommitPulls(t, rig, newerBy)
				if resolved {
					if _, err := rig.stack.rig.Database.Pool.Exec(t.Context(), `update pull_request_heads
						set attribution_complete = true, attribution_source = 'branch'
						where repo = $1 and number = 22415`, parityParentRepo); err != nil {
						t.Fatal(err)
					}
				}
				read, id, lines := readLoggedWithoutGitHub(t, rig, caller, "the read of the newer and older stored histories")
				rig.wantStands(t, read, "k1", passAtUnheaded, notKnownResult)
				newer, older := ownIncompleteHistoryCause(), incompleteParentHistoryCause(parityParentRepo)
				wantEarlier(t, lines, id, newer, earlierAt(newerBy, newerAt, "502"))
				wantCauseOnceFor(t, lines, id, newer, "k1")
				if resolved {
					if causes := causeLines(lines, id, older); len(causes) != 0 {
						t.Errorf("the settled parent still contributes causes: %v", causes)
					}
				} else {
					wantEarlier(t, lines, id, older, earlierAt(olderBy, olderAt, "500"))
					wantCauseOnceFor(t, lines, id, older, "k1")
				}
			})
		})
	}
}

func TestAFailedCommitPullStoreDoesNotRecordCoverageOrPreventAWriterRetry(t *testing.T) {
	t.Parallel()
	appKey := apitest.FixtureAppPEM(t)
	forEachCaller(t, func(t *testing.T, caller discoveryCaller) {
		rig := newDiagnosticsRig(t, appKey, "STOREHIST", nil)
		rig.Upload(t, parityBeforeMergeCheck)
		recordDiagnosticKeyless(t, rig, passAtUnheaded, "k1", unheadedCommit)
		pool := rig.stack.rig.Database.Pool
		if _, err := pool.Exec(t.Context(), `alter table pull_request_heads
			add constraint refuse_62_for_test check (number <> 62)`); err != nil {
			t.Fatal(err)
		}
		rig.namesUnattributedPull()
		history := messagesKey(parityRepo, 62)
		rig.github.Answer(history, discoveryServerError)
		ctx := delivery.WithReadID(t.Context(), "the writer whose head store failed")
		fact := delivery.MissingFact{Kind: delivery.FactCommitPulls, Repo: parityRepo, Commit: unheadedCommit}
		before := rig.github.Snapshot()
		if err := testResultsFactReads(rig.stack.rig.Deps).Resolve(ctx, fact); err == nil || !strings.Contains(err.Error(), "refuse_62_for_test") {
			t.Fatalf("writer answered %v, want the store refusal", err)
		}
		if asked := rig.github.Since(before); asked[history] == 0 {
			t.Fatalf("the writer never met the history failure: %v", asked)
		}
		if coverage, err := delivery.StoredCommitPullCoverage(t.Context(), pool, parityRepo, []string{unheadedCommit}); err != nil || len(coverage) != 0 {
			t.Fatalf("coverage after the failed store: %v, %v; want no row", coverage, err)
		}
		read := readWithoutGitHub(t, rig.discoveryRig, caller, "the read after the store rejected the incomplete head")
		wantNotKnown(t, read, "k1")
		if _, err := pool.Exec(t.Context(), `alter table pull_request_heads drop constraint refuse_62_for_test`); err != nil {
			t.Fatal(err)
		}
		rig.answersOneCommit("Tidy the build\n\nDispatch: "+rig.issue, rig.clock.Now())
		writeStoredCommitPulls(t, rig, "the writer that retried the commit")
		recovered := readWithoutGitHub(t, rig.discoveryRig, caller, "the read after the successful writer retry")
		wantPass(t, recovered, "k1", "yes", fmt.Sprintf("pull request 62 at %.7s: yes", unheadedCommit))
	})
}
