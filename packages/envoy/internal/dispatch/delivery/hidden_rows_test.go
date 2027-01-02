//go:build testhooks

package delivery

import (
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestACommitIsHiddenWithAnyPullRequestThatItHeads: of four pull requests, two name GDGT's issue and two HIDE's, and one of each
// stand at one head. Their heads, and a commit of no pull request, are read in the repository that GDGT opens and in one that only
// HIDE names.
func TestACommitIsHiddenWithAnyPullRequestThatItHeads(t *testing.T) {
	t.Parallel()
	const sealedRepo = "acme/sealed"
	shown, hidden, both, loose := strings.Repeat("1", 40), strings.Repeat("2", 40), strings.Repeat("3", 40), strings.Repeat("4", 40)
	rig := newItemProtectionRig(t)
	claimMarkExec(t, rig.pool, `update projects set default_repo = $1 where key = 'HIDE'`, sealedRepo)
	var pulls []PullRequestKey
	for index, pull := range []struct{ issue, head string }{{rig.own, shown}, {"HIDE-1", hidden}, {rig.own, both}, {"HIDE-1", both}} {
		number := 601 + index
		rig.spelledHead(t, gadgetsRepo, number, pull.head, pull.issue)
		rig.readWhole(t, gadgetsRepo, number, pull.issue)
		pulls = append(pulls, PullRequestKey{Repo: gadgetsRepo, Number: number})
	}
	claimMarkExec(t, rig.pool, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state) values ($1, 605, $2, 'work', 'main', 'open')`, sealedRepo, shown)
	commits := []string{shown, hidden, both, loose}
	outsider, member := RowReader{Projects: []string{deliveryProject, "GDGT"}, Open: true}, RowReader{Projects: []string{deliveryProject, "GDGT", "HIDE"}, Open: true}
	limited := RowReader{Projects: []string{"GDGT"}}
	for _, tc := range []struct {
		name, repo string
		reader     RowReader
		hidden     [4]bool
	}{
		{"the heads of a repository that GDGT opens", gadgetsRepo, outsider, [4]bool{false, true, true, false}},
		{"those heads to a limited member of GDGT", gadgetsRepo, limited, [4]bool{false, true, true, false}},
		{"those heads to a reader of HIDE", gadgetsRepo, member, [4]bool{}},
		{"the commits of a repository that only HIDE names", sealedRepo, outsider, [4]bool{true, true, true, true}},
		{"those commits to a limited member of GDGT", sealedRepo, limited, [4]bool{true, true, true, true}},
		{"those commits to a reader of HIDE", strings.ToUpper(sealedRepo), member, [4]bool{}},
	} {
		ctx := store.WithOwnerRules(rig.as(tc.reader.Projects...), t.Name(), []store.OwnerRule{store.OwnerReadsCommitRecords})
		var among map[string]bool
		var unseen []bool
		if err := rig.requests.InSnapshot(ctx, func(tx pgx.Tx) (err error) {
			if among, err = HiddenCommits(ctx, tx, tc.repo, commits, tc.reader); err == nil {
				unseen, err = HiddenPullRequests(ctx, tx, pulls, tc.reader)
			}
			return err
		}); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		if seesHidden := slices.Contains(tc.reader.Projects, "HIDE"); !slices.Equal(unseen, []bool{false, !seesHidden, false, !seesHidden}) {
			t.Errorf("%s: the pull requests are hidden: %v, want the second and the fourth: %t", tc.name, unseen, !seesHidden)
		}
		for index, commit := range commits {
			if among[commit] != tc.hidden[index] {
				t.Errorf("%s: %.7s is hidden: %t, want %t", tc.name, commit, among[commit], tc.hidden[index])
			}
		}
	}
}
