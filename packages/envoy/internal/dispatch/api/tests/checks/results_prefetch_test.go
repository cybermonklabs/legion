//go:build testhooks

package checks_test

import (
	"fmt"
	"maps"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestStoredHistoricalResultsKeepReadOnlyParity(t *testing.T) {
	t.Parallel()
	for _, branch := range []bool{false, true} {
		t.Run(fmt.Sprintf("branch=%t", branch), func(t *testing.T) {
			t.Parallel()
			pair := newParityPair(t, apitest.FixtureAppPEM(t))
			verification, check, lookup := siblingChecks, "k1", parityPulls
			if branch {
				verification, check, lookup = apitest.ParityDefaultBranchCheck, "d1", parityCompare
			}
			issue := pair.Issue(t, "PFP", verification)
			pair.each(func(stack *parityStack) {
				at := pair.clock.Now()
				if branch {
					const tip = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
					if err := delivery.RecordDefaultBranch(t.Context(), stack.rig.Database.Pool, parityRepo, "main", at, "push"); err != nil {
						t.Fatal(err)
					}
					if _, _, err := delivery.RecordBranchTip(t.Context(), stack.rig.Database.Pool, parityRepo, "main", tip, at); err != nil {
						t.Fatal(err)
					}
				} else {
					storeParityHead(t, stack.rig.Database, 61, apitest.HeadCommit, issue, at)
				}
			})
			commits := []string{behindHeadCommit, apitest.StrayCommit, apitest.IntegrationCommit}
			var ids, siblingIDs []string
			for _, sha := range commits {
				pair.recordWithoutApp(t, issue, check, sha)
				ids = append(ids, pair.writer.ids[len(pair.writer.ids)-1])
				if !branch {
					pair.recordWithoutApp(t, issue, "k3", sha)
					siblingIDs = append(siblingIDs, pair.writer.ids[len(pair.writer.ids)-1])
				}
			}
			pair.each(func(stack *parityStack) {
				before := stack.calls.Snapshot()
				outcome, err := api.NewResultsFacts(stack.rig.Deps).Settle(t.Context(), issue,
					delivery.SettlePolicy{Writer: "test", FailedBy: t.Name()}, delivery.NewReadCap(0))
				if err != nil || !outcome.Complete || outcome.Resolved != len(commits) {
					t.Fatalf("settle %s on %s = %+v, %v; want %d resolved facts", issue, stack.who, outcome, err, len(commits))
				}
				calls := stack.calls.Since(before)
				if got := calls[lookup]; got != len(commits) {
					t.Fatalf("the writer on %s made %d calls to %s, want %d; all calls %v", stack.who, got, lookup, len(commits), calls)
				}
			})
			read := pair.Read(t, issue, "three stored historical results")
			read.callsNone(t)
			assertLatencyResults(t, read.writer, check, ids, model.CommitOtherCommit)
			if branch {
				wantComparedWith(t, read.writer, check, "branch main")
			} else {
				basis := fmt.Sprintf("pull request 61 at %.7s", apitest.HeadCommit)
				wantComparedWith(t, read.writer, "k1", basis)
				wantComparedWith(t, read.writer, "k3", basis)
				assertLatencyResults(t, read.writer, "k3", siblingIDs, model.CommitOtherCommit)
			}
		})
	}
}

func TestSiblingChecksUseTheStoredHeadDespiteOtherGitHubHeads(t *testing.T) {
	t.Parallel()
	pair := newParityPair(t, apitest.FixtureAppPEM(t))
	issue := pair.Issue(t, "ORD", siblingChecks)
	pair.each(func(stack *parityStack) {
		storeParityHead(t, stack.rig.Database, 61, apitest.HeadCommit, issue, pair.clock.Now())
	})
	pair.Record(t, issue, "k1", behindHeadCommit)
	pair.Record(t, issue, "k3", apitest.HeadCommit)
	for _, stack := range []*parityStack{pair.writer, pair.readOnly} {
		path := "/repos/" + parityRepo + "/commits/" + behindHeadCommit + "/pulls"
		if sent := coldRequestsOf(stack.counter.Requests(), path); len(sent) != 1 || sent[0].Method != http.MethodGet {
			t.Fatalf("the writer on %s sent %s, want one GET %s", stack.who, coldRequestsText(sent), path)
		}
	}
	pair.github.answersPulls(func(sha string) string {
		if sha == behindHeadCommit {
			return parityOpenPull(61, behindHeadCommit, issue)
		}
		return parityOpenPull(62, apitest.NewHeadCommit, issue)
	})

	read := pair.Read(t, issue, "the stored head shared by the sibling checks")
	read.callsNone(t)
	basis := fmt.Sprintf("pull request 61 at %.7s", apitest.HeadCommit)
	wantComparedWith(t, read.writer, "k1", basis)
	wantComparedWith(t, read.writer, "k3", basis)
	apitest.StandsAt(t, read.writer, "k1", pair.writer.ids[0], "the result behind the stored head", model.CommitOtherCommit, false)
	standsAtBasis(t, read.writer, "k3", pair.writer.ids[1], basis)
	want := map[string]bool{fmt.Sprintf("pull request head %s#61 at %s, base main, open, issue %s", parityRepo, apitest.HeadCommit, issue): true}
	for _, stack := range []*parityStack{pair.writer, pair.readOnly} {
		if rows := parityRows(t, stack.rig.Database); !maps.Equal(rows, want) {
			t.Errorf("%s holds %v, want only the original head %v", stack.who, rows, want)
		}
	}
}

func TestResultsGETLeavesUnrecordedBranchMembershipForTheWriter(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	issue := rig.issue(t, coldRepo, "Work with a result off main", apitest.ParityDefaultBranchCheck)
	tip := coldOnMain(rig.github, coldRepo)
	commit := rig.github.stray(coldRepo)
	pool, at := rig.database.Pool, time.Now()
	if err := delivery.RecordDefaultBranch(t.Context(), pool, coldRepo, coldBranch, at, "push"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := delivery.RecordBranchTip(t.Context(), pool, coldRepo, coldBranch, tip, at); err != nil {
		t.Fatal(err)
	}
	result := rig.recordKeyless(t, issue, "d1", commit)
	writer := coldSettle{rig: rig, server: rig.server(t, nil)}
	coldReadEach(t, rig, issue, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "d1", result, commit, model.CommitUnknown, "not_recorded")
	})
	if facts := coldMissing(t, writer.server, issue, true); !holdsFact(facts, delivery.FactOnBranch, commit, coldBranch) {
		t.Fatalf("missing after both callers read both routes = %v, want main's membership of %s still missing", facts, commit)
	}
	var recorded bool
	if err := pool.QueryRow(t.Context(), `
		select exists (select 1 from branch_commit_reads where repo = $1 and branch = $2 and sha = $3)
	`, coldRepo, coldBranch, commit).Scan(&recorded); err != nil || recorded {
		t.Fatalf("after the GETs, branch membership row exists=%t, %v; want no row", recorded, err)
	}
	outcome, sent, err := writer.settle(t, issue, delivery.SettlePolicy{Writer: "test", FailedBy: t.Name()}, delivery.NewReadCap(1))
	if err != nil || !outcome.Complete || outcome.Resolved != 1 {
		t.Fatalf("settle %s = %+v, %v; want main's membership of %s resolved", issue, outcome, err, commit)
	}
	path := coldComparePath(coldRepo, tip, commit)
	if compares := coldCompares(sent); len(compares) != 1 || compares[0].Method != http.MethodGet || compares[0].Path != path {
		t.Fatalf("the writer sent %s, want one compare GET %s", coldRequestsText(sent), path)
	}
	coldReadEach(t, rig, issue, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "d1", result, commit, model.CommitOtherCommit, "")
	})
}
