//go:build testhooks

// Before the CI serving switch, a writer's results read at an installed parent's pull request,
// whose row is keyed under the parent with the fork as head_repo and no read_via, asks the CI
// reconcile for a whole read of the parent's row where the parent's record is incomplete
// (RunsWhole false), as main asked one of the row each reader's record belongs to (review round 5,
// finding 3). PR-only: the row shape it writes, a parent's key with head_repo and head_repo_id,
// exists on this branch alone.
package checks_test

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

// rowRepairRecords is the listener's record of each repository's pull request #70 at eachHeadH1,
// by repository, as the results read reads it.
type rowRepairRecords map[string]cistore.State

func (r rowRepairRecords) Head(_ context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	state, held := r[strings.ToLower(owner+"/"+repo)]
	return state, held && number == "70" && sha == apitest.EachHeadH1, nil
}

// rowRepairNoSuiteFacts is repo's whole record of #70 at eachHeadH1 without the facts of the
// suite its run holds: a record the settler's repair asks the suite's facts for.
func rowRepairNoSuiteFacts(repo string) cistore.State {
	state := partialParentState(repo, true)
	state.SuiteFacts = nil
	state.SettledHash = state.Hash()
	return state
}

// TestTheResultsReadAsksAWholeReadOfAnInstalledParentsIncompleteRecord: a writer's read at the
// head of an installed parent's pull request, the fork's commit, where the parent's record needs
// a repair and the fork's does not, asks a whole read of the parent's row, the row the CI
// reconcile reads the parent's record under. The read reaches the parent's key through the branch
// that reads the listener alone: comparedHeads holds the fork at the head, the repository the
// delivery row's head is in, while ordinaryHeads holds the parent at the head, the record the
// check reads (results_ci.go:225-232). GitHub lists no check run at the head, so no comparison of
// the fork's record asks anything: the request comes of the row's own record.
//
// A record needs a repair where it holds no whole run list, and where its run list is whole while
// the facts of a suite it holds are missing: the settler asks for both, and only a read of the
// parent's own repository brings them.
//
// Control: the parent's record whole and holding every suite's facts, where the read asks nothing.
//
// A check scoped to the fork reads the fork's key, which is the repository the row's head is in,
// so that head is compared and the read goes down the branch that lists GitHub. Its row is still
// the parent's, and the record its repair belongs to is still the parent's.
//
// Mutants: the branch that reads the listener alone schedules no repair
// (M-ListenerBranchSkipsTheRepair), the compared branch schedules none
// (M-ResultsReadSchedulesNoParentRepair), and a whole list with missing facts is held complete
// (M-ResultsReadIgnoresMissingSuiteFacts).
func TestTheResultsReadAsksAWholeReadOfAnInstalledParentsIncompleteRecord(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		scope  string
		parent cistore.State
		want   string
	}{
		{"the parent's run list incomplete", "", partialParentState(matrixParent, false), matrixParent},
		{"the parent's run list whole and a suite's facts missing", "", rowRepairNoSuiteFacts(matrixParent), matrixParent},
		{"a check scoped to the fork, the parent's run list incomplete", matrixFork, partialParentState(matrixParent, false), matrixParent},
		{"control, the parent's record whole", "", partialParentState(matrixParent, true), ""},
		{"control, a check scoped to the fork, the parent's record whole", matrixFork, partialParentState(matrixParent, true), ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			records := rowRepairRecords{
				strings.ToLower(matrixParent): row.parent,
				strings.ToLower(matrixFork):   partialParentState(matrixFork, true),
			}
			fake := apitest.NewCheckRunsFake()
			serving := testserver.ResultsGitHubOptions(t, map[string]bool{matrixFork: true, matrixParent: true}, nil, "main",
				func(string, string) (int, string) { return http.StatusOK, "diverged" }, checkRunsRoute(fake.Serve))
			serving.StagedCI, serving.CiRecords = true, records
			rig := testserver.NewBrokerTokenRigOn(t, serving)
			testserver.IssueInRepository(t, rig.Handler, "RESRR", matrixFork, "A row the reader's record belongs to")
			check := apitest.CiCheckKept
			if row.scope != "" {
				check += ` ci_repo="` + row.scope + `"`
			}
			key := apitest.IssueOfProject(t, rig.Handler, "RESRR", row.name, apitest.CiCheckBlock("c1", check))
			apitest.WriteHead(t, rig.Database, matrixParent, 70, apitest.EachHeadH1, "open", key)
			if _, err := rig.Database.Pool.Exec(t.Context(),
				`update pull_request_heads set head_repo = $3, head_repo_id = 4242 where repo = $1 and number = $2`,
				matrixParent, 70, matrixFork); err != nil {
				t.Fatalf("key #70 under %s with its head in %s: %v", matrixParent, matrixFork, err)
			}
			fake.Set(apitest.EachHeadH1)

			apitest.ReadResults(t, rig.Handler, key)

			var asked []string
			rows, err := rig.Database.Pool.Query(t.Context(),
				`select repo from pull_request_heads where number = 70 and ci_read_whole_sha is not null order by repo`)
			if err != nil {
				t.Fatalf("read the rows of #70 that ask a whole read: %v", err)
			}
			defer rows.Close()
			for rows.Next() {
				var repo string
				if err := rows.Scan(&repo); err != nil {
					t.Fatalf("read a row of #70 that asks a whole read: %v", err)
				}
				asked = append(asked, repo)
			}
			if got := strings.Join(asked, ","); got != row.want {
				t.Errorf("the read leaves %q asking a whole read of #70, want %q", got, row.want)
			}
		})
	}
}
