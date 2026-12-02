package delivery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	parityTemplate     = "delivery-sqlc-parity"
	parityRepo         = deliveryRepo
	paritySession      = "delivery-parity-session"
	parityProgram      = "web"
	parityRun          = int64(101)
	parityFailedRun    = int64(102)
	parityMissingJobs  = int64(103)
	parityWindowNumber = 7
	parityWindowHead   = "head-7"
	parityStep         = "parity-backfill"
	parityScope        = "parity-scope"
	parityCommit       = "c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1c1"
	parityMerge        = "abababababababababababababababababababab"
)

var parityStart = time.Date(2026, 11, 20, 0, 0, 0, 0, time.UTC)

func parityEnd() time.Time { return parityStart.Add(24 * time.Hour) }

func paritySettlement() cistore.Summary {
	return windowSettlement(parityWindowHead, 1, []windowSettledRun{{name: "ci-ok", id: 1, conclusion: "failure"}})
}

type paritySeed struct {
	settings DeliverySettings
	group    SessionGroup
}

// migrate closes the template's pool before OpenFrom clones it. In particular the group UUID
// and the timestamps its writers stamp are made once, not once per side of a comparison.
func (s *paritySeed) migrate(t *testing.T, url string) error {
	ctx := t.Context()
	database, err := store.Open(ctx, url)
	if err != nil {
		return fmt.Errorf("open parity template: %w", err)
	}
	defer database.Pool.Close()
	if err := database.Migrate(ctx); err != nil {
		return fmt.Errorf("migrate parity template: %w", err)
	}
	pool := database.Pool
	s.settings = seedDeliverySettings(t, ctx, pool)
	parityMust(t, "set delivery freshness", RecordReconcileSuccess(ctx, pool, parityStart))
	parityMust(t, "start backfill progress", StartBackfillProgress(ctx, pool, parityStep, parityScope, parityStart, parityEnd()))

	issue := seedHeadIssue(t, ctx, pool, parityWindowNumber)
	// Delivery only reads these results. Use the deploy tests' issue and check fixture.
	_, err = pool.Exec(ctx, `
		with artifact as (
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ($1, $2, 'deploy-check', 'deploy.md', 'doc', '{"kind":"system","id":"test"}') returning id
		), results as (
			insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id,
				check_version, check_sha256, role, commit_sha, verdict, actor, check_subject, check_program)
			select $1, $1, artifact.id, block, 1, 'digest', 'tester', $3, 'pass',
				'{"kind":"system","id":"test"}', 'production', $4
			from artifact cross join (values ('live'), ('retracted')) as checks(block)
			returning id, check_block_id
		)
		insert into check_result_retractions (result_id, reason, actor)
		select id, 'wrong commit', '{"kind":"system","id":"test"}' from results where check_block_id = 'retracted'`,
		issue, deliveryProject, parityCommit, parityProgram)
	parityMust(t, "seed live and retracted deploy checks", err)
	for _, pr := range []DeliveryPullRequest{
		changeTestPR(1, parityStart.Add(-time.Hour), "Merged before the window"),
		changeTestPR(2, parityStart.Add(time.Hour), "Merged inside the window"),
		changeTestPR(3, parityEnd(), "Merged at the exclusive end"),
		changeTestPR(4, parityStart.Add(2*time.Hour), "Partial and fetchable"),
		changeTestPR(5, parityStart.Add(3*time.Hour), "Partial and unfetchable"),
	} {
		pr.IssueKey = &issue
		pr.Partial = pr.Number >= 4
		if pr.Number == 2 {
			pr.Sessions = []string{paritySession, "another-session"}
		}
		parityMust(t, pr.Title, UpsertPullRequest(ctx, pool, pr))
	}
	parityMust(t, "mark a pull request unfetchable", MarkPullRequestUnfetchable(ctx, pool, parityRepo, 5, "not found"))
	seedTitlesIssue(t, ctx, pool)
	writeSessionEvent(t, ctx, pool, parityStart, actorJSON(t, model.Actor{
		Kind: "session", ID: paritySession, Origin: &model.ActorOrigin{SessionTitle: "Individual session"},
	}))
	s.group = createCommittedGroup(t, ctx, pool, "Parity group", paritySession)

	seedDeployRun(t, ctx, pool, parityRun, parityStart.Add(time.Hour), parityStart.Add(2*time.Hour), DeliveryJobConclusionSuccess)
	seedDeployRun(t, ctx, pool, parityFailedRun, parityStart.Add(-2*time.Hour), parityStart.Add(-time.Hour), DeliveryJobConclusionFailure)
	missing := changeTestRun(parityMissingJobs, DeliveryRunKindDeploy, parityEnd(), parityEnd())
	missing.HeadBranch, missing.Event = new("main"), new("push")
	parityMust(t, "store a run whose jobs cannot be fetched", UpsertRun(ctx, pool, missing))
	parityMust(t, "mark run jobs unfetchable", MarkRunJobsUnfetchable(ctx, pool, parityRepo, parityMissingJobs, "not found"))
	// The delivery API owns the warning writer, and no pilot statement reads these rows.
	_, err = pool.Exec(ctx, `insert into delivery_run_warnings (repo, run_id, job_names, apply_step)
		values ($1, $2, $3, '')`, parityRepo, parityMissingJobs, s.settings.ProductionJobNames)
	parityMust(t, "seed a warning for a run without a production job", err)
	_, _, err = RecordDeploy(ctx, pool, events.NewBroker(), parityRouteDeploy(parityCommit, parityStart))
	parityMust(t, "seed the route deploy", err)

	parityMust(t, "store an unchecked open head", UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: parityRepo, Number: parityWindowNumber, HeadSHA: parityWindowHead, HeadRef: "branch-7", BaseRef: "main",
		State: "open", IssueKey: &issue, AttributionComplete: true,
	}))
	parityMust(t, "store a checked merged head", UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{
		Repo: parityRepo, Number: 8, HeadSHA: parityCommit, HeadRef: "branch-8", BaseRef: "main",
		State: "merged", CheckedAt: &parityStart, MergedAt: &parityStart, MergeCommitSHA: parityMerge,
	}))
	// A head written by the old attribution rule is the case the rejudge arm selects.
	_, err = pool.Exec(ctx, `update pull_request_heads set attribution_rule = $3 where repo = $1 and number = $2`, parityRepo, 8, AttributionRuleVersion-1)
	parityMust(t, "mark the head as judged by an older rule", err)

	fake := newFakeGitHub(t)
	fake.handle("GET /repos/acme/widgets/compare/"+parityCommit+"..."+parityMerge, func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, map[string]any{"status": "behind"})
	})
	if got := (&Branches{}).CommitHolds(ctx, pool, fake.newTestClient(), parityRepo, parityCommit, parityMerge, parityStart, false); got != Holds {
		t.Fatalf("seed commit hold: %v", got)
	}
	parityMust(t, "reconcile the window repository", parityWindowRepository(t, pool))
	recordWindowSettlement(t, ctx, pool, paritySettlement())
	pr := changeTestPR(6, parityEnd().Add(time.Hour), "Merged after the window")
	parityMust(t, "store a pull request merged after the window", UpsertPullRequest(ctx, pool, pr))
	// Delivery writes log changes directly. The drain also needs a pending row, as an
	// issue-facts writer leaves through the database's outbox function.
	recordPending(t, ctx, pool, deliveryProject, 1)
	return nil
}

func parityRouteDeploy(commit string, at time.Time) model.Deploy {
	return model.Deploy{
		Repo: parityRepo, Program: parityProgram, Commit: commit, DeployedAt: at,
		URL: "https://github.com/acme/widgets/deployments", RecordedBy: groupTestActor,
	}
}

// A repository read also writes the window's merge group, pull request facts and review.
// Stand in for GitHub only; use the same delivery writer in the seed and on the traced pool.
func parityWindowRepository(t *testing.T, pool *store.Pool) error {
	t.Helper()
	fake := newFakeGitHub(t)
	fake.handle("POST /graphql", func(w http.ResponseWriter, req *http.Request) {
		var body struct{ Query string }
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		var data map[string]any
		switch {
		case strings.Contains(body.Query, "mergeQueue"):
			data = map[string]any{"repository": map[string]any{
				"nameWithOwner":    parityRepo,
				"defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": "base"}},
				"mergeQueue": map[string]any{"entries": map[string]any{
					"pageInfo": map[string]any{"hasNextPage": false},
					"nodes": []any{map[string]any{
						"headCommit":  map[string]any{"oid": "parity-merge-group"},
						"pullRequest": map[string]any{"number": parityWindowNumber, "headRefOid": parityWindowHead},
					}},
				}},
			}}
		case strings.Contains(body.Query, "search("):
			data = map[string]any{"search": map[string]any{
				"pageInfo": map[string]any{"hasNextPage": false},
				"nodes":    []any{windowTestPull(parityWindowNumber, "main")},
			}}
		default:
			t.Errorf("unexpected merge window query: %s", body.Query)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		data["rateLimit"] = map[string]any{"cost": 1, "remaining": 4999}
		mustEncode(t, w, map[string]any{"data": data})
	})
	fake.handle("GET /repos/acme/widgets/rules/branches/main", func(w http.ResponseWriter, _ *http.Request) {
		mustEncode(t, w, []any{map[string]any{"type": "required_status_checks", "parameters": map[string]any{
			"required_status_checks": []any{map[string]any{"context": "ci-ok"}},
		}}})
	})
	r := NewWindowReconcile(pool, fake.newTestClient(), &windowTestCI{}, []string{parityRepo}, nil)
	r.wait = func(context.Context, time.Duration) error { return nil }
	return r.repository(t.Context(), parityRepo, &windowPassCost{})
}
