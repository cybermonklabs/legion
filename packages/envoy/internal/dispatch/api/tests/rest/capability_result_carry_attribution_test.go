//go:build testhooks

package rest_test

import (
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
)

func TestCapabilityCarryUsesTheWritersStoredPullRequestAttribution(t *testing.T) {
	fillCapabilityMatrixAlone(t, "records")
	t.Parallel()
	const ownRepo = "acme/matrix-records"
	for _, row := range []struct {
		name, repo, readVia, state, commitRepo string
		ownHeldBoth, mixed, denied             bool
	}{
		{name: "linked-former-heads", repo: "acme/a-carry-linked", state: "open", commitRepo: "acme/a-carry-linked"},
		{name: "first-repository-wins", repo: "acme/a-carry-linked", state: "open", commitRepo: "acme/a-carry-linked", ownHeldBoth: true},
		{name: "parent-former-heads", repo: "acme-upstream/widgets", readVia: ownRepo, state: "open"},
		{name: "merged-linked-former-heads", repo: "acme/a-carry-linked", state: "merged", commitRepo: "acme/a-carry-linked"},
		{name: "closed-unmerged", repo: "acme/a-carry-linked", state: "closed", denied: true},
		{name: "parent-head-and-fork-history", repo: "acme-upstream/widgets", readVia: ownRepo, state: "open", mixed: true, denied: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int64
			family := capabilityMatrixFamilies["records"]
			family.options = func(t *testing.T) testserver.TestServerOptions { return matrixRecordsServers(t, &calls) }
			rig := newCapabilityMatrixRig(t, family, "browser")
			issue := matrixRecord(matrixCarryResults)
			for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
				head, previous, credited := apitest.FormerC, apitest.FormerA, ""
				if row.readVia != "" {
					credited = issue
				}
				if row.mixed {
					head, previous = apitest.FormerB, apitest.FormerE
					apitest.SeedExec(t, twin.Database, "the fork's current head", `insert into pull_request_heads
						(repo, number, head_sha, state, issue_key, event_at)
						values ($1, 80, $2, 'open', $3, now())`, ownRepo, apitest.FormerD, issue)
					apitest.SeedExec(t, twin.Database, "the fork's former head", `insert into pull_request_former_heads
						(repo, number, head_sha, event_at) values ($1, 80, $2, now())`, ownRepo, apitest.FormerA)
				}
				apitest.SeedExec(t, twin.Database, "the attributed pull request", `insert into pull_request_heads
					(repo, number, head_sha, state, issue_key, read_via, event_at)
					values ($1, 80, $2, $3, nullif($4, ''), nullif($5, ''), now())`,
					row.repo, head, row.state, credited, row.readVia)
				apitest.SeedExec(t, twin.Database, "the attributed pull request's former heads", `insert into pull_request_former_heads
					(repo, number, head_sha, event_at) select $1, 80, unnest($2::text[]), now()`,
					row.repo, []string{previous, apitest.FormerB})
				if row.readVia == "" {
					apitest.SeedExec(t, twin.Database, "the issue's linked pull request", `insert into issue_external_links
						(issue_key, url, kind) values ($1, $2, 'url')`, issue, "https://github.com/"+row.repo+"/pull/80")
				}
				if row.ownHeldBoth {
					apitest.SeedExec(t, twin.Database, "the issue repository's competing former head", `insert into pull_request_former_heads
						(repo, number, head_sha, event_at) values ($1, 700, $2, now())`, ownRepo, apitest.FormerB)
				}
			}
			targets := map[string]string{"issue": issue}
			policy := map[string]any{"check": matrixCarryCheck, "commit": apitest.FormerB, "carried_from": apitest.FormerA, "reason": apitest.CarryReason}
			before := calls.Load()
			response, _ := rig.TracedSend(t, rig.class, apitest.CapabilityRequest(rig.class, "dispatch_result", targets, policy))
			if got := calls.Load() - before; got != 0 {
				t.Fatalf("the stored carry capability made %d GitHub requests, want none", got)
			}
			answer := apitest.DecodeBody[apitest.CapabilityAnswerForTest](t, response)
			step := apitest.OneStep(t, row.name, answer)
			want := apitest.WantAllowed()
			if row.denied {
				want = apitest.WantDenied("CARRY_SOURCE_NOT_IN_PULL_REQUEST")
			}
			if answer.Decision != want.Verdict || len(answer.Gaps) != 0 || step.Verdict != want.Verdict ||
				step.Code != want.Code || step.Reason != "" || step.Input != "" ||
				step.Method != http.MethodPost || step.Route != "/api/v2/issues/{key}/result-carries" ||
				step.Path != "/api/v2/issues/"+issue+"/result-carries" {
				t.Fatalf("the carry capability answered %+v, want %s", answer, want)
			}
			call := rig.MakeCall(t, rig.class, "dispatch_result", callArguments(targets, policy), nil)
			apitest.RequireStepAsCall(t, row.name, step, call, want)
			status := http.StatusCreated
			if row.denied {
				status = http.StatusConflict
			}
			if call.Status != status {
				t.Fatalf("the carry answered %d %s, want %d", call.Status, call.Body, status)
			}
			if got := calls.Load() - before; got != 0 {
				t.Errorf("the stored carry capability and write made %d GitHub requests, want none", got)
			}
			for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
				wantRows := int64(0)
				if twin == rig.Call && !row.denied {
					wantRows = 1
				}
				if got := apitest.CountRows(t, twin.Database, `select count(*) from check_results
					where issue_key = $1 and commit_sha = $2`, issue, apitest.FormerB); got != wantRows {
					t.Errorf("the carry stored %d results, want %d", got, wantRows)
				}
			}
			if !row.denied {
				var repo, from string
				if err := rig.Call.Database.Pool.QueryRow(t.Context(), `select coalesce(commit_repo, ''), carried_from
					from check_results where issue_key = $1 and commit_sha = $2`, issue, apitest.FormerB).Scan(&repo, &from); err != nil {
					t.Fatalf("read the carried result: %v", err)
				}
				if repo != row.commitRepo || from != apitest.FormerA {
					t.Errorf("the carry stored repository %q and source %q, want %q and %q", repo, from, row.commitRepo, apitest.FormerA)
				}
			}
		})
	}
}
