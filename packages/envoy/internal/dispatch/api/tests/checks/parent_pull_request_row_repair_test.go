//go:build testhooks

package checks_test

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/testwait"
)

// rowRepairRecords is the listener's record of each repository's pull request #70 at eachHeadH1,
// by repository, as the results read reads it.
type rowRepairRecords map[string]cirecord.State

func (r rowRepairRecords) Head(_ context.Context, owner, repo, number, sha string) (cirecord.State, bool, error) {
	state, held := r[strings.ToLower(owner+"/"+repo)]
	return state, held && number == "70" && sha == apitest.EachHeadH1, nil
}

// rowRepairNoSuiteFacts is repo's whole record of #70 at eachHeadH1 without the facts of the
// suite its run holds: a record the settler's repair asks the suite's facts for.
func rowRepairNoSuiteFacts(repo string) cirecord.State {
	state := partialParentState(repo, true)
	state.SuiteFacts = nil
	state.SettledHash = state.Hash()
	return state
}

func TestAResultsReadWithoutLiveSuiteEvidenceAsksNoParentRepair(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		scope  string
		parent cirecord.State
	}{
		{"the parent's run list incomplete", "", partialParentState(matrixParent, false)},
		{"the parent's run list whole and a suite's facts missing", "", rowRepairNoSuiteFacts(matrixParent)},
		{"a check scoped to the fork, the parent's run list incomplete", matrixFork, partialParentState(matrixParent, false)},
		{"control, the parent's record whole", "", partialParentState(matrixParent, true)},
		{"control, a check scoped to the fork, the parent's record whole", matrixFork, partialParentState(matrixParent, true)},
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
			if len(asked) != 0 {
				t.Errorf("the read without a live run asking for missing suite facts queued repairs for %v", asked)
			}
		})
	}
}

func TestAForkScopedCheckDoesNotCreateRepairDebtOnAnInstalledParentRow(t *testing.T) {
	t.Parallel()
	check := apitest.CiCheckOrdinary + ` ci_check="` + apitest.CheckStatesJob + `" ci_repo="` + matrixFork + `"`
	r, standIn, reconciler := newScopedWholeReadRig(t, apitest.CheckStatesBlock("unit", check, "CI runs the fork's unit job."))
	from := len(standIn.requests)

	r.settle(t)
	reconciler.Pass(t.Context())

	if got := standIn.requests[from:]; len(got) != 0 {
		t.Errorf("the fork-scoped check on the parent's row sent requests %v, want none", got)
	}
}

func newScopedWholeReadRig(t *testing.T, verification string) (*parentMatrixRig, *reconcileStandIn, *cireconcile.Reconciler) {
	t.Helper()
	const number, sha = 70, apitest.EachHeadH1
	rig := newCheckStatesRigWith(t, verification, apitest.CheckStatesRigOptions{})
	r := &parentMatrixRig{CheckStatesRig: rig}
	r.seedParentHead(t, matrixShape{headRepo: matrixFork}, matrixHolder{issueRepo: matrixFork, attributed: true})
	for _, repo := range []string{matrixParent, matrixFork} {
		record := partialParentState(repo, false)
		record.Webhook, record.WebhookAt = true, time.Now().UnixMilli()
		body, err := json.Marshal(record)
		if err != nil {
			t.Fatalf("encode the partial record of %s: %v", repo, err)
		}
		rig.Listener.Put(record.Owner, record.Repo, number, sha, string(body))
	}

	standIn, client := newReconcileStandIn(t)
	reconciler := rig.Reconciler(t, client, nil)
	reconciler.Pass(t.Context())
	rig.Exec(t, `update pull_request_heads set event_at = now() - interval '1 hour'
		where repo = $1 and number = $2`, matrixParent, number)
	rig.Exec(t, `update pull_request_heads set ci_read_sha = head_sha, ci_read_version = ci_head_version
		where repo = $1 and number = $2`, matrixParent, number)
	return r, standIn, reconciler
}

func seedSameHeadForkRepair(t *testing.T, r *parentMatrixRig) {
	t.Helper()
	r.Exec(t, `update pull_request_heads
		set pull_request_id = 4242,
			ci_fork_repair = jsonb_build_object('repo', lower($2), 'sha', head_sha, 'pull_id', 4242, 'only_fork', false)
		where repo = $1 and number = 70`, matrixParent, matrixFork)
}

func TestTheSettlersForkScopedWholeReadRepairsOnlyTheFork(t *testing.T) {
	t.Parallel()
	const number, sha = 70, apitest.EachHeadH1
	check := apitest.CiCheckOrdinary + ` ci_check="` + apitest.CheckStatesJob + `" ci_repo="` + matrixFork + `"`
	r, standIn, reconciler := newScopedWholeReadRig(t, apitest.CheckStatesBlock("unit", check, "CI runs the fork's unit job."))
	seedSameHeadForkRepair(t, r)
	rig := r.CheckStatesRig
	parentOwner, parentName, _ := strings.Cut(matrixParent, "/")
	forkOwner, forkName, _ := strings.Cut(matrixFork, "/")
	parentBefore := rig.Listener.State(parentOwner, parentName, number, sha)
	r.settle(t)

	countRequests := func() int {
		standIn.mu.Lock()
		defer standIn.mu.Unlock()
		return len(standIn.requests)
	}
	wantWholeRead := func(from int, repo string) {
		t.Helper()
		requests := standIn.requests[from:]
		runsURL := "GET /repos/" + repo + "/commits/" + sha + "/check-runs"
		var lists int
		for _, request := range requests {
			if request == runsURL {
				lists++
			}
			if strings.Contains(request, "/repos/") && (repo == "" || !strings.Contains(request, "/repos/"+repo+"/")) {
				t.Errorf("whole read for %q sent %s to another repository", repo, request)
			}
		}
		if repo != "" && lists != 1 {
			t.Errorf("whole read for %s listed its check runs %d times, want 1 (requests %v)", repo, lists, requests)
		}
	}
	from := countRequests()
	standIn.concluded(sha, 902, "success")
	arrived, release := standIn.Hold(sha)
	defer release()
	done := goPass(t, reconciler)
	select {
	case <-arrived:
	case <-done:
		t.Fatalf("the worker finished without reading check runs for the fork-scoped request at %.7s", sha)
	case <-t.Context().Done():
		t.Fatalf("the worker did not reach the check run listing: %v", t.Context().Err())
	}

	if err := delivery.RequestCIWholeReads(t.Context(), rig.Database.Pool, []delivery.CIWholeRead{{Repo: matrixParent, Number: number, SHA: sha}}); err != nil {
		t.Fatalf("queue the legacy parent request while the fork read is in flight: %v", err)
	}
	release()
	testwait.Receive(t, "the fork-scoped pass to finish", done)
	wantWholeRead(from, matrixFork)

	if got := rig.Listener.State(forkOwner, forkName, number, sha); !got.RunsWhole || got.Checks[apitest.CheckStatesJob].CheckRunID != 902 {
		t.Errorf("the fork record is whole=%t and holds run %d, want whole with run 902", got.RunsWhole, got.Checks[apitest.CheckStatesJob].CheckRunID)
	}
	if got := rig.Listener.State(parentOwner, parentName, number, sha); got.RunsWhole || got.Hash() != parentBefore.Hash() {
		t.Errorf("the fork read changed the parent's partial record: whole=%t hash=%s, want whole=false hash=%s", got.RunsWhole, got.Hash(), parentBefore.Hash())
	}
	if got := apitest.CiReadWholeSHA(t, rig.Database, matrixParent, number); got != sha {
		t.Errorf("after the fork read the legacy parent request names %q, want %s", got, sha)
	}

	from = countRequests()
	standIn.concluded(sha, 903, "success")
	reconciler.Pass(t.Context())
	wantWholeRead(from, matrixParent)
	if got := apitest.CiReadWholeSHA(t, rig.Database, matrixParent, number); got != "" {
		t.Errorf("after the parent read the legacy request names %q, want it cleared", got)
	}
	from = countRequests()
	reconciler.Pass(t.Context())
	wantWholeRead(from, "")
}

// TestTwoCIScopesAskEachRepositorysWholeReadInOneSettlement: the parent's pull request #70, whose
// head is the fork's commit H1 and whose CI repair names the fork beside the parent (only_fork
// false), holds two checks, one scoped to the fork and one to the parent, and both repositories'
// records are partial. Main kept two rows for #70, the parent's and the fork's, and each asked its
// own whole read. This branch keeps one row, and one settlement asks a scoped read of each
// repository (the row's own whole read is not standing). The next pass answers the parent's scoped
// read with the row's own read and the fork's on its own: it lists each repository's check runs once
// and completes both records. The repair's completion mark settles with no request, and a later fork
// webhook on the fork's whole record asks GitHub nothing.
func TestTwoCIScopesAskEachRepositorysWholeReadInOneSettlement(t *testing.T) {
	t.Parallel()
	const number, sha = 70, apitest.EachHeadH1
	check := apitest.CiCheckOrdinary + ` ci_check="` + apitest.CheckStatesJob + `"`
	verification := apitest.CheckStatesBlock("fork-unit", check+` ci_repo="`+matrixFork+`"`, "CI runs the fork's unit job.") + "\n" +
		apitest.CheckStatesBlock("parent-unit", check+` ci_repo="`+matrixParent+`"`, "CI runs the parent's unit job.")
	r, standIn, reconciler := newScopedWholeReadRig(t, verification)
	seedSameHeadForkRepair(t, r)
	countRequests := func() int {
		standIn.mu.Lock()
		defer standIn.mu.Unlock()
		return len(standIn.requests)
	}
	// listings counts the check run listings at H1 since from, by lowercased repository.
	listings := func(from int) map[string]int {
		standIn.mu.Lock()
		defer standIn.mu.Unlock()
		listed := map[string]int{}
		for _, request := range standIn.requests[from:] {
			rest, found := strings.CutPrefix(request, "GET /repos/")
			if repo, listing := strings.CutSuffix(rest, "/commits/"+sha+"/check-runs"); found && listing {
				listed[strings.ToLower(repo)]++
			}
		}
		return listed
	}
	standIn.concluded(sha, 904, "success")
	r.settle(t)
	from := countRequests()
	reconciler.Pass(t.Context())
	want := map[string]int{strings.ToLower(matrixParent): 1, strings.ToLower(matrixFork): 1}
	if got := listings(from); !maps.Equal(got, want) {
		t.Errorf("the first pass listed check runs %v, want each repository once, %v (provider requests %v)", got, want, standIn.requests[from:])
	}
	forkOwner, forkName, _ := strings.Cut(matrixFork, "/")
	for _, repo := range []string{matrixParent, matrixFork} {
		owner, name, _ := strings.Cut(repo, "/")
		if got := r.Listener.State(owner, name, number, sha); !got.RunsWhole || got.Checks[apitest.CheckStatesJob].CheckRunID != 904 {
			t.Errorf("after the first pass %s's record is whole=%t with run %d, want whole with run 904", repo, got.RunsWhole, got.Checks[apitest.CheckStatesJob].CheckRunID)
		}
	}
	if got := dueMarksHeld(t, r.Database, r.Issue); got == 0 {
		t.Fatal("the repair left no check state mark for the next settlement")
	}
	testserver.SettleOwed(t, r.CheckStatesRig)
	from = countRequests()
	reconciler.Pass(t.Context())
	if got := standIn.requests[from:]; len(got) != 0 {
		t.Errorf("the repair's mark alone caused another pass to send provider requests %v, want none", got)
	}

	since := testserver.DatabaseNow(t, r.Database.Pool).UnixMilli()
	testwait.Until(t, "the next webhook to carry a new observation time", func() (int64, bool) {
		now := time.Now().UnixMilli()
		return now, now > since
	})
	r.Listener.Webhook(forkOwner, forkName, number, sha, "fork-event", 905, "completed", "success", apitest.CiRunCompletedAt)
	standIn.concluded(sha, 906, "success")
	r.settle(t)
	from = countRequests()
	reconciler.Pass(t.Context())
	if got := listings(from); len(got) != 0 {
		t.Errorf("a later fork webhook on the fork's whole record led to check run listings %v, want none", got)
	}
}
