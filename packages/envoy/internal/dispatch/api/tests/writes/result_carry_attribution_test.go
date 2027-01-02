//go:build testhooks

package writes_test

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
)

func TestACarryUsesTheWritersStoredPullRequestAttribution(t *testing.T) {
	fillWriteMatrixAlone(t, "records")
	t.Parallel()
	const ownRepo = "acme/matrix-records"
	for _, row := range []struct {
		name, repo, readVia, state, commitRepo string
		ownHeldBoth, mixed, denied             bool
	}{
		{name: "linked-former-heads", repo: "acme/a-carry-linked", state: "open", commitRepo: "acme/a-carry-linked"},
		{name: "ambiguous-between-two-pulls", repo: "acme/a-carry-linked", state: "open", ownHeldBoth: true},
		{name: "parent-former-heads", repo: "acme-upstream/widgets", readVia: ownRepo, state: "open"},
		{name: "merged-linked-former-heads", repo: "acme/a-carry-linked", state: "merged", commitRepo: "acme/a-carry-linked"},
		{name: "closed-unmerged", repo: "acme/a-carry-linked", state: "closed", denied: true},
		{name: "parent-head-and-fork-history", repo: "acme-upstream/widgets", readVia: ownRepo, state: "open", mixed: true, denied: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int64
			ranges := apitest.NewCarryRanges(t)
			family := writeMatrixFamilies["records"]
			family.options = func(t *testing.T) testserver.TestServerOptions { return matrixRecordsServers(t, &calls, ranges) }
			rig := newWriteMatrixRig(t, family, "browser")
			issue := matrixRecord(matrixCarryResults)
			head, previous, credited := apitest.FormerC, apitest.FormerA, ""
			if row.readVia != "" {
				credited = issue
			}
			if row.mixed {
				head, previous = apitest.FormerB, apitest.FormerE
				apitest.SeedExec(t, rig.Database, "the fork's current head", `insert into pull_request_heads
					(repo, number, head_sha, state, issue_key, event_at)
					values ($1, 80, $2, 'open', $3, now())`, ownRepo, apitest.FormerD, issue)
				apitest.SeedExec(t, rig.Database, "the fork's former head", `insert into pull_request_former_heads
					(repo, number, head_sha, event_at) values ($1, 80, $2, now())`, ownRepo, apitest.FormerA)
			}
			apitest.SeedExec(t, rig.Database, "the attributed pull request", `insert into pull_request_heads
				(repo, number, head_sha, base_ref, state, issue_key, read_via, event_at)
				values ($1, 80, $2, 'main', $3, nullif($4, ''), nullif($5, ''), now())`,
				row.repo, head, row.state, credited, row.readVia)
			apitest.SeedExec(t, rig.Database, "the attributed pull request's former heads", `insert into pull_request_former_heads
				(repo, number, head_sha, event_at) select $1, 80, unnest($2::text[]), now()`,
				row.repo, []string{previous, apitest.FormerB})
			if row.readVia == "" {
				apitest.SeedExec(t, rig.Database, "the issue's linked pull request", `insert into issue_external_links
					(issue_key, url, kind) values ($1, $2, 'url')`, issue, "https://github.com/"+row.repo+"/pull/80")
			}
			if row.ownHeldBoth {
				apitest.WriteHeadOf(t, rig.Database, ownRepo, 700, issue, apitest.PushOf(apitest.NewHeadCommit, head, 30))
			}
			want, wantRows := apitest.CallAnswers(http.StatusCreated, ""), int64(1)
			target := head
			if row.denied {
				want, wantRows = apitest.CallAnswers(http.StatusConflict, "CARRY_SOURCE_NOT_IN_PULL_REQUEST"), 0
				target = apitest.FormerB
			} else {
				ranges.Confirm(t, rig.Database, row.repo, 80, apitest.FormerA, head)
				if row.ownHeldBoth {
					want, wantRows = apitest.CallAnswers(http.StatusConflict, "CARRY_RANGE_NOT_CONFIRMED"), 0
				}
			}
			before := calls.Load()
			apitest.RequireCall(t, row.name, rig.MakeCall(t, rig.class, "dispatch_result", map[string]any{
				"issue": issue, "check": matrixCarryCheck, "commit": target, "carried_from": apitest.FormerA, "reason": apitest.CarryReason,
			}, nil), want)
			if got := calls.Load() - before; got != 0 {
				t.Errorf("the carry of a stored head made %d GitHub requests outside the contents-token fixture, want none", got)
			}
			if got := apitest.CountRows(t, rig.Database, `select count(*) from check_results
				where issue_key = $1 and commit_sha = $2`, issue, target); got != wantRows {
				t.Errorf("the carry stored %d results, want %d", got, wantRows)
			}
			if !row.denied && !row.ownHeldBoth {
				var repo, from string
				if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(commit_repo, ''), carried_from
					from check_results where issue_key = $1 and commit_sha = $2`, issue, target).Scan(&repo, &from); err != nil {
					t.Fatalf("read the carried result: %v", err)
				}
				if repo != row.commitRepo || from != apitest.FormerA {
					t.Errorf("the carry stored repository %q and source %q, want %q and %q", repo, from, row.commitRepo, apitest.FormerA)
				}
			}
		})
	}
}
