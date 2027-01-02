package delivery

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func commitOf(digit string) string { return strings.Repeat(digit, 40) }

// TestARequestUsesTheRecordsOfCommitsWithNoRightToTheirTables takes the tables away from the role of a request. What a request
// records about a commit is there when another asks, each under the rule that its route declares, and without that rule
// nothing is read.
func TestARequestUsesTheRecordsOfCommitsWithNoRightToTheirTables(t *testing.T) {
	t.Parallel()
	rig := newItemProtectionRig(t)
	const tables = "branch_commits, commit_holds, commit_pull_reads, deploys"
	claimMarkExec(t, rig.pool, `revoke all on `+tables+` from `+store.RequestRole)
	for table := range strings.SplitSeq(tables, ", ") {
		if _, err := rig.requests.Exec(rig.outsider, `select from `+table); err == nil || !strings.Contains(err.Error(), "permission denied") {
			t.Fatalf("a request reads %s: %v, want permission denied", table, err)
		}
	}
	under := func(rules ...store.OwnerRule) context.Context {
		return store.WithOwnerRules(rig.outsider, t.Name(), rules)
	}
	writes, reads := under(store.OwnerKeepsCommitAnswers), under(store.OwnerReadsCommitRecords)
	now := time.Now().UTC().Truncate(time.Second)
	commit, merge := commitOf("a"), commitOf("b")

	if err := recordBranchComparison(writes, rig.requests, gadgetsRepo, "main", commit, true, now); err != nil {
		t.Fatalf("record the branch of a commit: %v", err)
	}
	if answer, found, err := readBranchCommit(reads, rig.requests, gadgetsRepo, "main", commit); err != nil || !found || !answer.OnBranch {
		t.Errorf("the branch of the commit is %+v, found %t, %v; want it on main", answer, found, err)
	}

	storeCommitHolds(writes, rig.requests, gadgetsRepo, commit, merge, true, now)
	if answer, err := new(Branches).CommitHolds(reads, rig.requests, nil, nil, gadgetsRepo, commit, merge, now, true); err != nil || answer != Holds {
		t.Errorf("the commit %s the merge, %v; want that it holds it", answer, err)
	}
	pulls := []MergedPullRequest{{Repo: gadgetsRepo, Number: 1, MergeCommitSHA: commit}, {Repo: gadgetsRepo, Number: 2, MergeCommitSHA: merge}}
	if left, err := WithoutContainedMerges(reads, rig.requests, gadgetsRepo, pulls); err != nil || len(left) != 1 || left[0].Number != 1 {
		t.Errorf("the merges that no other holds are %+v, %v; want #1 alone", left, err)
	}

	pair := [2]string{gadgetsRepo, commit}
	if err := RecordCommitPullAnswered(writes, rig.requests, gadgetsRepo, commit, now.Add(24*time.Hour), now, false); err != nil {
		t.Fatalf("record that the commit's pull requests are known: %v", err)
	}
	if answered, err := AnsweredCommitPulls(reads, rig.requests, []string{commit}, now); err != nil || !answered[pair] {
		t.Errorf("the answered commits are %v, %v; want %v", answered, err, pair)
	}
	if err := SweepCommitPullReads(writes, rig.requests, now.Add(25*time.Hour)); err != nil {
		t.Fatalf("sweep the answers that ended: %v", err)
	}
	if answered, err := AnsweredCommitPulls(reads, rig.requests, []string{commit}, now); err != nil || len(answered) != 0 {
		t.Errorf("after the sweep the answered commits are %v, %v; want none", answered, err)
	}

	stated := routeDeploy("renderer", 1)
	records := under(store.OwnerRecordsDeploys)
	if _, created, err := RecordDeploy(records, rig.requests, events.NewBroker(), stated); err != nil || !created {
		t.Fatalf("record a deploy: created %t, %v", created, err)
	}
	if _, repeated, err := RepeatedDeploy(records, rig.requests, stated); err != nil || !repeated {
		t.Errorf("the deploy told once more is repeated: %t, %v", repeated, err)
	}
	if deploys, err := CurrentDeploys(reads, rig.requests, stated.Repo); err != nil || len(deploys) != 1 || deploys[0].Commit != stated.Commit {
		t.Errorf("the current deploys are %+v, %v; want the recorded one", deploys, err)
	}
	if deploys, err := CurrentDeploys(writes, rig.requests, stated.Repo); err == nil {
		t.Errorf("a route that declares no read of the records gets %+v", deploys)
	}
}
