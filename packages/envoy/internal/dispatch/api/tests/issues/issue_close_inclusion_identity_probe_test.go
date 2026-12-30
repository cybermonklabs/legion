//go:build testhooks

package issues_test

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func TestAVerifiedCloseKeepsTheRepositoryIdentityFromReportAcceptance(t *testing.T) {
	t.Parallel()
	const reusedID = apitest.InclusionRepoID + 10
	for _, tc := range []struct {
		name        string
		change      string
		cached      bool
		knownAtTake bool
	}{
		{name: "reused name before the first comparison", change: "reuse", knownAtTake: true},
		{name: "reused name after a comparison was cached", change: "reuse", cached: true, knownAtTake: true},
		{name: "same repository renamed before the first comparison", change: "rename", knownAtTake: true},
		{name: "same repository renamed after a comparison was cached", change: "rename", cached: true, knownAtTake: true},
		{name: "current identity known but the original binding was unknown"},
		{name: "a different pull shares the same Git objects", change: "other", knownAtTake: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newInclusionCloseRig(t)
			attempt := rig.Setup(t, apitest.CloseRepo, apitest.NearHeadCommit, apitest.MergeCommit, inclusionPull)
			if !tc.knownAtTake {
				apitest.SeedExec(t, rig.Database, "no pull identity was available at acceptance",
					`update pull_request_heads set pull_repository_id = null, pull_request_id = null where repo = $1`, apitest.CloseRepo)
			}
			receipt := rig.acceptIdentityProbeReport(t, attempt)
			if tc.knownAtTake {
				rig.requireAcceptedPullIDs(t, receipt, apitest.InclusionRepoID, apitest.TestPullID(apitest.InclusionRepoID, inclusionPull))
			} else {
				rig.requireAcceptedPullIDs(t, receipt, 0, 0)
			}
			if !tc.knownAtTake {
				rig.setRepositoryID(t, apitest.CloseRepo, apitest.InclusionRepoID)
			}
			if tc.cached {
				child := apitest.CreateChildIssue(t, rig.Handler, rig.Project, rig.Issue, "A child keeps the same accepted report open.\n")
				testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseChildOpen, child.Key)
				rig.requireDelivered(t, attempt, true)
				rig.requireCompares(t, 1)
				apitest.CloseIssue(t, rig.Handler, child.Key)
			} else {
				rig.requireCompares(t, 0)
			}
			if tc.change == "other" {
				// The task's own reported pull still counts when it credits no issue
				// (workflowstore.taskPullEvidenceQuery), so another issue takes its credit.
				elsewhere := apitest.CreatedIssue(t, "create the issue the original pull now credits",
					apitest.CreateIssueUnder(t, rig.Handler, rig.Project, "Another issue", "", map[string]any{"spec": "A spec\n"}))
				apitest.SeedExec(t, rig.Database, "detach the original pull", `update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`,
					apitest.CloseRepo, inclusionPull, elsewhere.Key)
				apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, inclusionPull+1, apitest.NearHeadCommit, rig.Issue, "main", apitest.MergeCommit)
			} else if tc.change != "" {
				apitest.SeedExec(t, rig.Database, "the renamed repository's default branch is still protected",
					`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					values ($1, 'main', 'base', '{}', now()) on conflict (repo) do nothing`, apitest.InclusionRepo)
				rig.setRepositoryID(t, apitest.InclusionRepo, apitest.InclusionRepoID)
				apitest.SeedExec(t, rig.Database, "the same GitHub pull moves to the repository's new name",
					`update pull_request_heads set repo = $3 where repo = $1 and number = $2`, apitest.CloseRepo, inclusionPull, apitest.InclusionRepo)
				apitest.VerifyFixturePullRepository(t, rig.Database, apitest.InclusionRepo, inclusionPull)
				rig.setRepositoryID(t, apitest.CloseRepo, reusedID)
				if tc.change == "reuse" {
					apitest.SeedExec(t, rig.Database, "the original pull is no longer attributed here",
						`update pull_request_heads set issue_key = null where repo = $1 and number = $2`, apitest.InclusionRepo, inclusionPull)
					apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.CloseRepo, inclusionPull, apitest.NearHeadCommit, rig.Issue, "main", apitest.MergeCommit)
					rig.setRepositoryID(t, apitest.CloseRepo, reusedID)
				}
			}
			response := rig.requestClose(t)
			if tc.change == "rename" {
				testserver.WantClosed(t, response, core.CloseOutcomeClosedForTest)
				rig.requireDelivered(t, attempt, true)
				rig.requireCompares(t, 1)
				t.Logf("verified close returned HTTP %d with %d comparison", response.Code, rig.compares.Load())
				return
			}
			compares := int32(0)
			if tc.cached {
				compares = 1
			}
			if got := rig.compares.Load(); got != compares {
				t.Errorf("the request used the name's current GitHub identity for a new comparison of accepted report %s: comparisons=%d, want %d", receipt, got, compares)
			}
			var rebound bool
			if err := rig.Database.Pool.QueryRow(t.Context(), `select exists (select from workflow_merge_inclusions
				where accepted_attempt = $1 and repository_id = $2 and included)`, attempt, reusedID).Scan(&rebound); err != nil {
				t.Fatal(err)
			}
			if rebound {
				t.Errorf("the replacement repository received affirmative evidence for the original accepted report %s", receipt)
			}
			testserver.WantCloseRefused(t, response, apicode.CloseDeliveryMissing, inclusionTask)
			rig.requireDelivered(t, attempt, false)
			t.Logf("verified close returned HTTP %d with %d comparisons", response.Code, rig.compares.Load())
		})
	}
}

func TestAVerifiedCloseUsesARefreshedPullForAnUpgradedReceipt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		head     string
		compares int32
		identity string
	}{
		{name: "exact head", head: apitest.HeadCommit, identity: "known"},
		{name: "earlier report", head: apitest.NearHeadCommit, compares: 1, identity: "known"},
		{name: "missing identity", head: apitest.HeadCommit},
		{name: "ambiguous identity", head: apitest.HeadCommit, identity: "ambiguous"},
		{name: "ambiguous pull ID in the same repository", head: apitest.HeadCommit, identity: "ambiguous pull"},
		{name: "duplicate name with the same pair is still ambiguous", head: apitest.HeadCommit, identity: "duplicate"},
		{name: "genuine rename keeps an open observation at the reported name", head: apitest.HeadCommit, identity: "renamed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newInclusionCloseRig(t)
			attempt := rig.Setup(t, apitest.CloseRepo, tc.head, apitest.MergeCommit, inclusionPull)
			receipt := rig.upgradeLegacyReceipt(t, attempt)
			rig.anchorLaunch(t, attempt, apitest.InclusionRepoID)
			rig.requireAcceptedPullIDs(t, receipt, 0, 0)
			missing := testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing)
			if want := fmt.Sprintf("%s stays open: For task %s, the identity of the reported pull request is not yet known.", rig.Issue, inclusionTask); missing.Reason != want {
				t.Fatalf("missing identity reason = %q, want %q", missing.Reason, want)
			}
			rig.requireCompares(t, 0)

			switch tc.identity {
			case "known":
				rig.setRepositoryID(t, apitest.CloseRepo, apitest.InclusionRepoID)
				testserver.WantClosed(t, rig.requestClose(t), core.CloseOutcomeClosedForTest)
				rig.requireDelivered(t, attempt, true)
			case "renamed":
				rig.setRepositoryID(t, apitest.CloseRepo, apitest.InclusionRepoID)
				apitest.SeedExec(t, rig.Database, "retain the old name's open observation",
					`update pull_request_heads set state = 'open', merge_commit_sha = '', merged_at = null,
					 event_at = now() - interval '1 hour' where repo = $1 and number = $2`, apitest.CloseRepo, inclusionPull)
				apitest.SeedExec(t, rig.Database, "record the renamed repository's protected branch",
					`insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
					 values ($1, 'main', 'base', '{}', now())`, apitest.InclusionRepo)
				apitest.WriteKnownMergeOnBase(t, rig.Database, apitest.InclusionRepo, inclusionPull, tc.head, rig.Issue, "main", apitest.MergeCommit)
				apitest.VerifyFixturePullRepository(t, rig.Database, apitest.InclusionRepo, inclusionPull)
				rig.setRepositoryID(t, apitest.InclusionRepo, apitest.InclusionRepoID)
				testserver.WantClosed(t, rig.requestClose(t), core.CloseOutcomeClosedForTest)
				rig.requireDelivered(t, attempt, true)
			case "ambiguous", "ambiguous pull", "duplicate":
				rig.setRepositoryID(t, apitest.CloseRepo, apitest.InclusionRepoID)
				alternate := strings.ToUpper(apitest.CloseRepo)
				apitest.WriteKnownMergeOnBase(t, rig.Database, alternate, inclusionPull, tc.head, rig.Issue, "main", apitest.MergeCommit)
				rig.setRepositoryID(t, alternate, apitest.InclusionRepoID)
				switch tc.identity {
				case "ambiguous":
					rig.setRepositoryID(t, alternate, apitest.InclusionRepoID+10)
				case "ambiguous pull":
					apitest.SeedExec(t, rig.Database, "record a different pull ID for the same number",
						`update pull_request_heads set pull_request_id = pull_request_id + 1
						 where repo = $1 and number = $2`, alternate, inclusionPull)
				}
				ambiguous := testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing)
				want := fmt.Sprintf("%s stays open: For task %s, more than one attributed pull request matches %s#%d. Resolve the duplicate attribution before retrying.",
					rig.Issue, inclusionTask, apitest.CloseRepo, inclusionPull)
				if ambiguous.Reason != want {
					t.Fatalf("ambiguous identity reason = %q, want %q", ambiguous.Reason, want)
				}
				rig.requireDelivered(t, attempt, false)
			default:
				rig.requireDelivered(t, attempt, false)
			}
			rig.requireCompares(t, tc.compares)
			rig.requireAcceptedPullIDs(t, receipt, 0, 0)
		})
	}
}

// A legacy receipt names its pull request, but only the GitHub ids its launch recorded credit a
// delivery (R34): a launch without them credits nothing, and neither does a replacement pull
// request under the same name.
func TestAVerifiedCloseCreditsALegacyReceiptOnlyThroughItsLaunchIDs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		anchor bool
		reason string
	}{
		{name: "a launch without placement", reason: ": its launch recorded no GitHub ids of the pull request."},
		{name: "a replacement under the same name", anchor: true, reason: "."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newInclusionCloseRig(t)
			attempt := rig.Setup(t, apitest.CloseRepo, apitest.HeadCommit, apitest.MergeCommit, inclusionPull)
			receipt := rig.upgradeLegacyReceipt(t, attempt)
			observed := int64(apitest.InclusionRepoID)
			if tc.anchor {
				rig.anchorLaunch(t, attempt, apitest.InclusionRepoID)
				observed += 10
			}
			rig.setRepositoryID(t, apitest.CloseRepo, observed)
			refused := testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing)
			want := fmt.Sprintf("%s stays open: For task %s, the identity of the reported pull request is not yet known%s", rig.Issue, inclusionTask, tc.reason)
			if refused.Reason != want {
				t.Fatalf("legacy receipt reason = %q, want %q", refused.Reason, want)
			}
			rig.requireDelivered(t, attempt, false)
			rig.requireCompares(t, 0)
			rig.requireAcceptedPullIDs(t, receipt, 0, 0)
		})
	}
}

func (rig *inclusionCloseRig) upgradeLegacyReceipt(t *testing.T, attempt string) string {
	t.Helper()
	const version = 20261226044647
	const proofVersion = 20261229030157
	for _, migration := range []struct {
		version int
		path    string
	}{
		{proofVersion, "migrations/20261229030157_delivery_pull_requests_whole_keys.down.sql"},
		{version, "migrations/20261226044647_workflow_merge_inclusions_attempt.down.sql"},
	} {
		down, err := fs.ReadFile(store.Migrations(), migration.path)
		if err != nil {
			t.Fatal(err)
		}
		apitest.SeedExec(t, rig.Database, "restore the schema that predates identity columns", string(down))
		apitest.SeedExec(t, rig.Database, "restore the earlier schema migration history", `delete from schema_migrations where version = $1`, int64(migration.version))
	}
	var receipt string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select id::text from workflow_run_reports
		where run_id = $1 and state = 'accepted'`, attempt).Scan(&receipt); err != nil {
		t.Fatal(err)
	}
	applied, err := rig.Database.MigrateVersions(t.Context(), nil, []int{version, proofVersion})
	if err != nil || len(applied) != 2 || applied[0] != version || applied[1] != proofVersion {
		t.Fatalf("identity upgrade applied %v, %v, want versions %d and %d", applied, err, version, proofVersion)
	}
	return receipt
}

// anchorLaunch records at the attempt's launch the GitHub ids of its pull request under the
// repository id given, as each launch confirmed since placements carry ids does.
func (rig *inclusionCloseRig) anchorLaunch(t *testing.T, attempt string, repositoryID int64) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "record the pull request's GitHub ids at launch", `update workflow_run_launches
		set placement = jsonb_build_object('workspace', 'worktree', 'place_key', 'default', 'repository', $3::text,
			'pull_request', $4::int, 'repository_id', $5::bigint, 'pull_id', $6::bigint)
		where issue_key = $1 and run_id = $2 and launch = 1`,
		rig.Issue, attempt, apitest.CloseRepo, inclusionPull, repositoryID, apitest.TestPullID(repositoryID, inclusionPull))
}

func TestAVerifiedCloseWaitsForAHalfBoundReportAtTheExactHead(t *testing.T) {
	t.Parallel()
	t.Run("only the repository was observed", func(t *testing.T) {
		t.Parallel()
		rig := newInclusionCloseRig(t)
		attempt := rig.Setup(t, apitest.CloseRepo, apitest.HeadCommit, apitest.MergeCommit, inclusionPull)
		apitest.SeedExec(t, rig.Database, "only the repository ID was observed",
			`update pull_request_heads set pull_request_id = null where repo = $1 and number = $2`, apitest.CloseRepo, inclusionPull)
		receipt := rig.acceptIdentityProbeReport(t, attempt)
		rig.requireAcceptedPullIDs(t, receipt, 0, 0)
		rig.setRepositoryID(t, apitest.CloseRepo, apitest.InclusionRepoID)
		testserver.WantCloseRefused(t, rig.requestClose(t), apicode.CloseDeliveryMissing, inclusionTask, "not yet known")
		rig.requireDelivered(t, attempt, false)
		rig.requireCompares(t, 0)
	})
}

func (rig *inclusionCloseRig) requireAcceptedPullIDs(t *testing.T, receipt string, repositoryID, pullID int64) {
	t.Helper()
	var matches bool
	if err := rig.Database.Pool.QueryRow(t.Context(), `select
		pull_repository_id is not distinct from nullif($2::bigint, 0)
		and pull_request_id is not distinct from nullif($3::bigint, 0)
		from workflow_run_reports where id = $1`, receipt, repositoryID, pullID).Scan(&matches); err != nil {
		t.Fatal(err)
	}
	if !matches {
		t.Fatalf("report %s did not record the expected pull identity (%d, %d)", receipt, repositoryID, pullID)
	}
}

func (rig *inclusionCloseRig) acceptIdentityProbeReport(t *testing.T, attempt string) string {
	t.Helper()
	ctx := t.Context()
	tx, err := rig.Database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(rig.Issue)); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `delete from workflow_run_reports where issue_key = $1 and run_id = $2`, rig.Issue, attempt); err != nil {
		t.Fatal(err)
	}
	identity, err := workflowstore.ReadReportPullIdentity(ctx, tx, rig.Issue, apitest.CloseRepo, inclusionPull)
	if err != nil {
		t.Fatal(err)
	}
	receipt, err := workflowstore.InsertRunReport(ctx, tx, report.Receipt{
		Issue: rig.Issue, Run: attempt, Launch: 1, Status: report.Accepted,
		Facts: report.Facts{Summary: fmt.Sprintf("Report the accepted head for pull request %d", inclusionPull), Verdict: "pass", Commit: apitest.HeadCommit,
			PullRequest: &report.ResultPullRequest{Repository: apitest.CloseRepo, Number: inclusionPull}},
	}, "", identity)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return receipt
}
