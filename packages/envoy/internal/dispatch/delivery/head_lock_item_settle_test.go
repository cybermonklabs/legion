package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func settleItemMarks(ctx context.Context, pool *store.Pool) error {
	return (&store.Store{Pool: pool}).SettleItemClaimMarks(ctx, "")
}

func unattributedHead(repo string, number int) PullRequestHead {
	head := crossingHead(repo, number, "", formerH0, formerHeadsAt(0))
	head.IssueKey, head.AttributionSource, head.Title = nil, string(sourceNone), "the work"
	return head
}

func requireItemMarksSettled(t *testing.T, rig *itemProtectionRig) {
	t.Helper()
	if marks := claimMarkCount(t, rig.pool); marks != 0 {
		t.Errorf("the settle left %d marks, want none", marks)
	}
}

func TestAnItemSettleAndTheCIOfItsCommitDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const (
		repo   = "octo-org/octo-repo"
		number = 148
		runID  = 7201
	)
	for _, tc := range []struct {
		name    string
		removed bool
	}{
		{name: "a stored head"},
		{name: "a removed head", removed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, unattributedHead(repo, number)); err != nil {
				t.Fatalf("seed the head: %v", err)
			}
			started := ciEnvelope(contracts.GithubCheckRun, "settle-started", crossingRunBody(runID, formerH0, "in_progress", ""))
			if err := commitCI(rig.ctx, rig.pool, started, 1, 1, false); err != nil {
				t.Fatalf("seed the check run: %v", err)
			}
			if tc.removed {
				if _, err := rig.pool.Exec(rig.ctx, `delete from pull_request_heads where repo = $1 and number = $2`, repo, number); err != nil {
					t.Fatalf("remove the head: %v", err)
				}
			}
			if err := settleItemMarks(rig.ctx, rig.pool); err != nil {
				t.Fatalf("settle the seeded item: %v", err)
			}
			rig.link(t, hiddenIssue, fmt.Sprintf("https://github.com/%s/pull/%d", repo, number))

			completed := ciEnvelope(contracts.GithubCheckRun, "settle-completed", crossingRunBody(runID, formerH0, "completed", "success"))
			runCrossing(t, rig.pool,
				crossingWriter{name: "the CI batch", run: func(ctx context.Context, pool *store.Pool) error {
					return commitCI(ctx, pool, completed, 1, 2, false)
				}}, statementWith("insert into ci_check_runs ("),
				crossingWriter{name: "the item settle", run: settleItemMarks})

			requireItemMarksSettled(t, rig)
			var conclusion string
			var targets []string
			var claims int
			if err := rig.pool.QueryRow(rig.ctx, `select conclusion, target_project_keys,
					(select count(*) from applied_deliveries where delivery_id = 'settle-completed')
				from ci_check_runs where check_run_id = $1`, int64(runID)).Scan(&conclusion, &targets, &claims); err != nil {
				t.Fatalf("read what the crossing committed: %v", err)
			}
			if conclusion != "success" || claims != 1 {
				t.Errorf("the check run concluded %q under %d claims, want success under one", conclusion, claims)
			}
			if !slices.Contains(targets, "HIDE") {
				t.Errorf("the check run is of the projects %v, want the linked issue's HIDE among them", targets)
			}
		})
	}
}

func TestAnItemSettleAndARunOfItsPullRequestDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const (
		number         = 149
		stored, arrive = int64(number), int64(1149)
	)
	for _, tc := range []struct {
		name   string
		headed bool
	}{
		{name: "a delivery with its head", headed: true},
		{name: "a delivery without a head"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			if tc.headed {
				if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, unattributedHead(gadgetsRepo, number)); err != nil {
					t.Fatalf("seed the head: %v", err)
				}
			}
			if _, err := rig.pool.Exec(rig.ctx, `insert into delivery_pull_requests (repo, number, title, url, author, created_at, merged_at, partial)
				values ($1, $2, 'the work', $3, 'octocat', $4, $5, false)`, gadgetsRepo, number,
				fmt.Sprintf("https://github.com/%s/pull/%d", gadgetsRepo, number), firstSourceMerged.Add(-time.Hour), firstSourceMerged); err != nil {
				t.Fatalf("seed the delivery: %v", err)
			}
			rig.recordRun(t, number)
			if err := settleItemMarks(rig.ctx, rig.pool); err != nil {
				t.Fatalf("settle the seeded item: %v", err)
			}
			rig.link(t, hiddenIssue, fmt.Sprintf("https://github.com/%s/pull/%d", gadgetsRepo, number))

			ctx := testwait.Context(t)
			holder := holdOneRow(t, ctx, rig.pool, `select 1 from delivery_runs where repo = $1 and run_id = $2`, gadgetsRepo, stored)
			crossWithAnArrivingRun(t, ctx, rig, number, arrive, holder, crossingWriter{name: "the item settle", run: settleItemMarks})

			requireItemMarksSettled(t, rig)
			var claimed bool
			var reached int
			if err := rig.pool.QueryRow(rig.ctx, `select
					(select $3 = any(item_claim_issue_keys) from pull_request_items where repo = $1 and number = $2)
						and (select $3 = any(item_claim_issue_keys) from delivery_pull_requests where repo = $1 and number = $2),
					(select count(*) from delivery_runs where repo = $1 and run_id in ($4, $5) and 'HIDE' = any(target_project_keys))`,
				gadgetsRepo, number, hiddenIssue, stored, arrive).Scan(&claimed, &reached); err != nil {
				t.Fatalf("read what the crossing committed: %v", err)
			}
			if !claimed || reached != 2 {
				t.Errorf("the item and its delivery claim %s: %t, and %d of its two runs are of HIDE, want both claims and both runs", hiddenIssue, claimed, reached)
			}
		})
	}
}

func TestAWriteOfADeliveryAndARunOfItsPullRequestDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const (
		number         = 151
		stored, arrive = int64(number), int64(1151)
		holdsRun       = `select 1 from delivery_runs where repo = $1 and run_id = $2 for update`
		holdsItem      = `select 1 from pull_request_items where repo = $1 and number = $2 for no key update`
	)
	delivered := func(issue string) DeliveryPullRequest {
		return DeliveryPullRequest{
			Repo: gadgetsRepo, Number: number, Title: "the work", URL: firstSourceURL(number), Author: "octocat",
			IssueKey: &issue, MergedAt: &firstSourceMerged, Attribution: ownHead(gadgetsRepo, AttributionInputs{}),
		}
	}
	for _, tc := range []struct {
		name, hold string
		linked     bool
		write      func(ctx context.Context, rig *itemProtectionRig, pool *store.Pool) error
	}{
		{name: "an attribution pass", hold: holdsRun, linked: true, write: func(ctx context.Context, _ *itemProtectionRig, pool *store.Pool) error {
			moved, err := NewAttributor().AttributePullRequests(ctx, pool, nil, 100)
			if err == nil && moved == 0 {
				var state string
				if readErr := pool.QueryRow(ctx, `select jsonb_pretty(jsonb_build_object(
					'deliveries', (select jsonb_agg(to_jsonb(d)) from delivery_pull_requests d),
					'heads', (select jsonb_agg(to_jsonb(h)) from pull_request_heads h),
					'links', (select jsonb_agg(to_jsonb(l)) from issue_external_links l),
					'projects', (select jsonb_agg(jsonb_build_object('key', p.key, 'repo', p.default_repo)) from projects p),
					'ids', (select jsonb_agg(to_jsonb(i)) from project_repository_ids i)))`).Scan(&state); readErr != nil {
					return readErr
				}
				err = errors.New("the pass moved no row PROBE " + state)
			}
			return err
		}},
		{name: "a completed pull request", hold: holdsRun, write: func(ctx context.Context, rig *itemProtectionRig, pool *store.Pool) error {
			return UpsertPullRequest(ctx, pool, delivered(rig.own))
		}},
		{name: "forgotten inputs", hold: holdsItem, write: func(ctx context.Context, _ *itemProtectionRig, pool *store.Pool) error {
			return ForgetAttributionInputs(ctx, pool, gadgetsRepo, number)
		}},
		{name: "a deleted delivery", hold: holdsItem, write: func(ctx context.Context, _ *itemProtectionRig, pool *store.Pool) error {
			_, err := DeletePullRequest(ctx, pool, DeliverySettings{}, gadgetsRepo, number, time.Now().Add(time.Hour))
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			if err := UpsertPullRequest(rig.ctx, rig.pool, delivered(rig.away)); err != nil {
				t.Fatalf("seed the delivery: %v", err)
			}
			rig.recordRun(t, number)
			if tc.linked {
				seedHeadRowIDs(t, rig.ctx, rig.pool, gadgetsRepo, number, rig.away)
				rig.link(t, rig.own, firstSourceURL(number))
			}

			ctx := testwait.Context(t)
			holder, err := rig.pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the row's holder: %v", err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			if tag, err := holder.Exec(ctx, tc.hold, gadgetsRepo, number); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("hold one row by %s: %d rows, %v", tc.hold, tag.RowsAffected(), err)
			}
			crossWithAnArrivingRun(t, ctx, rig, number, arrive, holder, crossingWriter{name: tc.name, run: func(ctx context.Context, pool *store.Pool) error {
				return tc.write(ctx, rig, pool)
			}})

			var agree int
			if err := rig.pool.QueryRow(rig.ctx, `select count(*) from delivery_runs r join pull_request_items i on i.repo = r.repo and i.number = r.pr_number
				where r.repo = $1 and r.run_id in ($2, $3) and r.target_project_keys = i.target_project_keys`, gadgetsRepo, stored, arrive).Scan(&agree); err != nil {
				t.Fatalf("read what the crossing committed: %v", err)
			}
			if agree != 2 {
				t.Errorf("%d of the pull request's two runs are of its item's projects, want both", agree)
			}
		})
	}
}

func TestAWriteOfADeliveryAndAnUpdateOfItsRunDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const number = 152
	for _, tc := range []struct {
		name  string
		named bool
	}{
		{name: "a run that names the pull request", named: true},
		{name: "a run of the pull request's commit alone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newItemProtectionRig(t)
			started := firstSourceMerged.Add(-time.Hour)
			run := changeTestRun(number, DeliveryRunKindPRChecks, started, started)
			run.Repo, run.HeadSHA = gadgetsRepo, firstSourceHead(number)
			if tc.named {
				run.PRNumber = new(number)
			} else {
				head := unattributedHead(gadgetsRepo, number)
				head.HeadSHA = run.HeadSHA
				if err := UpsertPullRequestHead(rig.ctx, rig.pool, nil, head); err != nil {
					t.Fatalf("seed the head: %v", err)
				}
			}
			delivered := DeliveryPullRequest{
				Repo: gadgetsRepo, Number: number, Title: "the work", URL: firstSourceURL(number), Author: "octocat",
				IssueKey: &rig.away, MergedAt: &firstSourceMerged, Attribution: ownHead(gadgetsRepo, AttributionInputs{}),
			}
			if err := UpsertPullRequest(rig.ctx, rig.pool, delivered); err != nil {
				t.Fatalf("seed the delivery: %v", err)
			}
			if err := UpsertRun(rig.ctx, rig.pool, run); err != nil {
				t.Fatalf("seed the run: %v", err)
			}

			ctx := testwait.Context(t)
			updater := holdOneRow(t, ctx, rig.pool, `select 1 from delivery_runs where repo = $1 and run_id = $2`, gadgetsRepo, number)
			writerPool, writerPID := crossingPool(t, rig.pool, nil, leavesTheCycle)
			delivered.IssueKey = &rig.own
			written := make(chan error, 1)
			go func() { written <- UpsertPullRequest(ctx, writerPool, delivered) }()
			if err, ended := storetest.WaitForQueuedBehind(t, updater, writerPID, written); ended {
				t.Fatalf("the delivery's write ended (%v) while its run's row was held", err)
			}
			_, updateErr := updater.Exec(ctx, `update delivery_runs set completed_at = started_at + interval '1 minute', conclusion = 'success'
				where repo = $1 and run_id = $2`, gadgetsRepo, number)
			if updateErr == nil {
				updateErr = updater.Commit(ctx)
			} else if err := updater.Rollback(ctx); err != nil {
				t.Fatalf("release the run's row: %v", err)
			}
			writeErr := testwait.Receive(t, "the delivery's write to end", written)
			requireNotDeadlocked(t, "the run's update", updateErr)
			requireNotDeadlocked(t, "the delivery's write", writeErr)

			var followed bool
			if err := rig.pool.QueryRow(rig.ctx, `select r.target_project_keys = i.target_project_keys and i.item_claim_issue_keys = array[$3::text]
				from delivery_runs r, pull_request_items i where r.repo = $1 and r.run_id = $2 and i.repo = $1 and i.number = $2`,
				gadgetsRepo, number, rig.own).Scan(&followed); err != nil {
				t.Fatalf("read what the crossing committed: %v", err)
			}
			if !followed {
				t.Errorf("the run does not follow its pull request to %s", rig.own)
			}
		})
	}
}

func crossWithAnArrivingRun(t *testing.T, ctx context.Context, rig *itemProtectionRig, number int, arrive int64, holder pgx.Tx, writer crossingWriter) {
	t.Helper()
	writerPool, writerPID := crossingPool(t, rig.pool, nil, endsTheCycle)
	written := make(chan error, 1)
	go func() { written <- writer.run(ctx, writerPool) }()
	if err, ended := storetest.WaitForQueuedBehind(t, holder, writerPID, written); ended {
		t.Fatalf("%s ended (%v) while its row was held", writer.name, err)
	}

	started := firstSourceMerged.Add(-time.Hour)
	run := changeTestRun(arrive, DeliveryRunKindPRChecks, started, started)
	run.Repo, run.PRNumber, run.HeadSHA = gadgetsRepo, &number, firstSourceHead(number)
	runPool, runPID := crossingPool(t, rig.pool, nil, leavesTheCycle)
	recorded := make(chan error, 1)
	go func() { recorded <- UpsertRun(ctx, runPool, run) }()
	runErr, ended := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: rig.pool}, writerPID, runPID, recorded)
	t.Logf("the arriving run queued behind %s: %t", writer.name, !ended)
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the held row: %v", err)
	}
	writeErr := testwait.Receive(t, writer.name+" to end", written)
	if !ended {
		runErr = testwait.Receive(t, "the arriving run to be stored", recorded)
	}
	requireNotDeadlocked(t, writer.name, writeErr)
	requireNotDeadlocked(t, "the arriving run", runErr)
	if writeErr != nil || runErr != nil {
		t.FailNow()
	}
}
