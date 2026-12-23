package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// movedWriteCheck is one case of TestMovedWritesKeepTheirChecks: its census row, and the case made
// on a database of its own.
type movedWriteCheck struct {
	row  string
	make func(t *testing.T) (*store.Store, storetest.CheckCase)
}

// TestMovedWritesKeepTheirChecks changes the state each moved write of delivery checks while the
// write waits for its lock outside its transaction, and requires the answer the changed state
// calls for (storetest.RunCheckCase).
//
//nolint:paralleltest // each case holds storetest.HeldWaitTransactionBound, a wall-clock bound, across a lock try.
func TestMovedWritesKeepTheirChecks(t *testing.T) {
	for _, check := range []movedWriteCheck{
		{"relay/R59", appliedOnceCheck},
		{"relay/R60", changeDrainCheck},
		{"relay/R61", ciIntakeCommitCheck},
		{"relay/R63", ciFetchRecordCheck},
		{"relay/R64", mergedHeadCICheck},
		{"relay/R67", deployedEventCheck},
		{"relay/R68", routeDeployCheck},
		{"relay/R69", productionDeploysCheck},
		{"relay/R70", gitHubAuthorityCheck},
		{"relay/R73", sessionGroupDeleteCheck},
		{"relay/R74", parentMoveCheck},
		{"relay/R75", headWriteCheck},
		{"relay/R77", linkedReadsCheck},
		{"relay/R79", completedPullRequestCheck},
		{"relay/R80", windowObservationCheck},
		{"relay/R81", windowPullRequestEventCheck},
		{"relay/R82", windowMergeGroupCheck},
		{"relay/R83", windowMergeableCheck},
		{"relay/R84", windowQueueFailureCheck},
		{"relay/R85", approvalCheckAsksCheck},
		{"relay/R86", windowMarkUnreadCheck},
		{"relay/R87", windowClaimRetryCheck},
		{"relay/R88", parkLinkReadsCheck},
		{"relay/R89", checksFailureCheck},
	} {
		t.Run(check.row, func(t *testing.T) {
			db, c := check.make(t)
			storetest.RunCheckCase(t, db, c)
		})
	}
}

// heldRow is the lock of the rows statement locks, or writes, taken in the holder.
func heldRow(statement string, args ...any) storetest.HeldWaitLock {
	return storetest.HeldWaitLock{Take: func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, statement, args...)
		return err
	}}
}

// changing is a CheckCase.Change that runs statement in the holder's transaction.
func changing(statement string, args ...any) func(context.Context, pgx.Tx) error {
	return func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, statement, args...)
		return err
	}
}

// reading answers query's one value, read on pool, as name=value, or the read's error.
func reading(ctx context.Context, pool *store.Pool, name, query string, args ...any) string {
	var value any
	if err := pool.QueryRow(ctx, query, args...).Scan(&value); err != nil {
		return name + "=" + storetest.CheckErr(err)
	}
	return fmt.Sprintf("%s=%v", name, value)
}

// pgCode is the SQLSTATE of the server error err carries, or none, for a write whose answer joins
// a GitHub failure whose words name the test's own server.
func pgCode(err error) string {
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		return pgErr.Code
	}
	return "none"
}

// appliedOnceCheck: the write of a run for delivery claim-59 waits for an older writer's claim of
// the same delivery's run effect, which it commits meanwhile with the run. The write's claim keeps
// its `on conflict do nothing` and writes nothing again.
func appliedOnceCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	pool, _ := deliveryTestPool(t)
	writer, _ := oneConnectionPool(t, pool)
	return &store.Store{Pool: pool}, storetest.CheckCase{
		Row:  "relay/R59",
		Form: "waitForClaim",
		Lock: heldRow(`insert into applied_deliveries (delivery_id, effect) values ('claim-59', $1)`, effectRun),
		Write: func(ctx context.Context) string {
			err := UpsertRun(withDeliveryID(ctx, "claim-59"), writer, claimSiteRun(5901))
			return "err=" + storetest.CheckErr(err) + " " + reading(ctx, pool, "runs", `select count(*) from delivery_runs where run_id = 5901`)
		},
		// The holder's claim, taken with the lock, is the change: its commit applies the effect.
		Change: func(context.Context, pgx.Tx) error { return nil },
		Want:   "err=nil runs=0",
	}
}

// changeDrainCheck: a drain of the pending delivery changes waits for the change log's lock, whose
// holder, another process's drain, moves them meanwhile. The drain reads the pending rows under
// the lock and moves none again.
func changeDrainCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	pool, ctx := deliveryTestPool(t)
	if err := UpsertRun(ctx, pool, claimSiteRun(6001)); err != nil {
		t.Fatalf("seed run 6001: %v", err)
	}
	var pending, logged int64
	if err := pool.QueryRow(ctx, `select (select count(*) from delivery_changes_pending), (select count(*) from delivery_changes)`).Scan(&pending, &logged); err != nil || pending == 0 {
		t.Fatalf("%d pending changes, %v; want the run's", pending, err)
	}
	return &store.Store{Pool: pool}, storetest.CheckCase{
		Row:  "relay/R60",
		Form: "BeginHolding",
		Lock: storetest.HeldKey(ChangeLogKey()),
		Write: func(ctx context.Context) string {
			moved, err := drainOneBatch(ctx, pool)
			return fmt.Sprintf("moved=%d err=%s %s", moved, storetest.CheckErr(err),
				reading(ctx, pool, "logged", `select (select count(*) from delivery_changes_pending) || '/' || (select count(*) from delivery_changes)`))
		},
		Change: changing(`select delivery_changes_drain(250)`),
		Want:   fmt.Sprintf("moved=0 err=nil logged=0/%d", logged+pending),
	}
}

// ciPositionAt seeds durable's CI position at epoch, applied and fetched to 10.
func ciPositionAt(t *testing.T, pool *store.Pool, durable string, epoch int64) time.Time {
	t.Helper()
	at := time.Now().UTC().Truncate(time.Microsecond)
	if _, err := pool.Exec(t.Context(), `insert into ci_event_positions
			(durable, worker, last_applied_seq, last_applied_published_at, last_commit_at, fetched_seq, stream_epoch)
		values ($1, 0, 10, $2, now(), 10, $3)`, durable, at, epoch); err != nil {
		t.Fatal(err)
	}
	return at
}

// ciStreamAgain is a CheckCase.Change of the gap watch that finds durable's stream created again:
// the position moves to the new epoch, at its start.
func ciStreamAgain(durable string, epoch int64) func(context.Context, pgx.Tx) error {
	return changing(`update ci_event_positions set stream_epoch = $2, last_applied_seq = 0, fetched_seq = 0 where durable = $1 and worker = 0`, durable, epoch)
}

// ciIntakeCommitCheck: a CI batch of the stream at epoch waits for the durable's key, whose holder,
// the gap watch, finds the stream created again meanwhile. The batch's record of what it applied
// keeps its epoch check and moves no position of the new stream.
func ciIntakeCommitCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	pool, _ := deliveryTestPool(t)
	const epoch int64 = 1_797_000_000_000_061
	at := ciPositionAt(t, pool, ciIntakeDurable, epoch)
	intake := newCIIntake(newCIIntakeTuning(), nil, pool, nil, cievents.NewRegistry(), nil)
	return &store.Store{Pool: pool}, storetest.CheckCase{
		Row:  "relay/R61",
		Form: "BeginHolding",
		Lock: storetest.HeldKey(cievents.DurableKey(ciIntakeDurable)),
		Write: func(ctx context.Context) string {
			_, err := intake.commit(ctx, epoch, []cievents.Raw{{Subject: "outside.ci", StreamEpoch: epoch, StreamSeq: 11, PublishedAt: at}}, true, 11, at)
			return "err=" + storetest.CheckErr(err) + " " +
				reading(ctx, pool, "applied", `select last_applied_seq from ci_event_positions where durable = $1 and worker = 0`, ciIntakeDurable)
		},
		Change: ciStreamAgain(ciIntakeDurable, epoch+1),
		Want:   "err=nil applied=0",
	}
}

// ciFetchRecordCheck: the record of a fetch of the stream at epoch waits for the durable's key,
// whose holder, the gap watch, finds the stream created again meanwhile. The record keeps its epoch
// check and refuses.
func ciFetchRecordCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	pool, _ := deliveryTestPool(t)
	const durable = "dispatch-ci-check"
	const epoch int64 = 1_797_000_000_000_063
	at := ciPositionAt(t, pool, durable, epoch)
	return &store.Store{Pool: pool}, storetest.CheckCase{
		Row:  "relay/R63",
		Form: "BeginHolding",
		Lock: storetest.HeldKey(cievents.DurableKey(durable)),
		Write: func(ctx context.Context) string {
			err := recordCIFetch(ctx, pool, durable, epoch, 15, at, at)
			return "err=" + storetest.CheckErr(err) + " " +
				reading(ctx, pool, "fetched", `select fetched_seq from ci_event_positions where durable = $1 and worker = 0`, durable)
		},
		Change: ciStreamAgain(durable, epoch+1),
		Want:   "err=dispatch ci intake: fetch position has no row for the stream epoch fetched=0",
	}
}

// mergedHeadCICheck: the keep of #7's CI runs at its head waits for the head's lock, whose holder,
// the merge, records #7 merged at that head meanwhile. The keep reads the merge under the lock and
// keeps the runs.
func mergedHeadCICheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	pool, ctx := deliveryTestPool(t)
	head := sha("c")
	storeMarksHead(t, ctx, pool, "acme/widgets", 7, head, "open", "")
	record := cistore.State{Checks: map[string]cistore.Check{
		"unit": {Name: "unit", CheckRunID: 9001, URL: "https://github.com/acme/widgets/runs/9001", Status: "completed",
			Conclusion: "success", ObservedAt: "2026-12-01T09:00:00Z", AppID: keptAppID},
	}}
	return &store.Store{Pool: pool}, storetest.CheckCase{
		Row:  "relay/R64",
		Form: "BeginHolding",
		Lock: storetest.HeldKey(mergedHeadKey("acme/widgets", head)),
		Write: func(ctx context.Context) string {
			err := RecordMergedHeadCI(ctx, pool, "acme/widgets", 7, head, record, mergedHeadSourceMerge)
			return "err=" + storetest.CheckErr(err) + " " + reading(ctx, pool, "runs", `select count(*) from ci_merged_head_runs where head_sha = $1`, head)
		},
		Change: changing(`update pull_request_heads set state = 'merged' where repo = 'acme/widgets' and number = 7`),
		Want:   "err=nil runs=1",
	}
}

// deployedEventCheck: the issue.deployed record of #601, shipped, waits for its issue's owner,
// whose holder, another pass, records it meanwhile. The record's mark keeps its
// `deployed_event_at is null` check, and the record appends no event.
func deployedEventCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	seedDeployedIssues(t, ctx, pool)
	merged := time.Date(2024, 1, 1, 1, 0, 0, 0, time.UTC)
	seedMergedPullRequest(t, ctx, pool, "acme/widgets", 601, merged, deployedIssue)
	seedDeployRun(t, ctx, pool, 910, merged.Add(time.Hour), merged.Add(70*time.Minute), DeliveryJobConclusionSuccess)
	attributeLinearHistory(t, ctx, pool, "acme/widgets", settings.Production())
	shipped, err := listUnrecordedShipped(ctx, pool, "acme/widgets")
	if err != nil || len(shipped) != 1 {
		t.Fatalf("the shipped pull requests: %+v, %v; want #601", shipped, err)
	}
	return &store.Store{Pool: pool}, storetest.CheckCase{
		Row:  "relay/R67",
		Form: "BeginHolding",
		Lock: storetest.HeldOwner(store.IssueOwner(deployedIssue), store.OwnerHoldStatement),
		Write: func(ctx context.Context) string {
			wrote, err := recordDeployedEvent(ctx, pool, events.NewBroker(), shipped[0])
			return fmt.Sprintf("wrote=%t err=%s %s", wrote, storetest.CheckErr(err),
				reading(ctx, pool, "events", `select count(*) from events where issue_key = $1 and type = $2`, deployedIssue, DeployedEventType))
		},
		Change: changing(`update delivery_pull_requests set deployed_event_at = now() where repo = 'acme/widgets' and number = 601`),
		Want:   "wrote=false err=nil events=0",
	}
}

// routeDeployCheck: the record of the renderer's generation 4 waits for its program's lock, whose
// holder records generation 5 meanwhile. The record reads the newest generation under the lock and
// refuses an older one.
func routeDeployCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	pool, _ := deliveryTestPool(t)
	deploy, newer := routeDeploy("renderer", 1), routeDeploy("renderer", 2)
	deploy.Generation = new(int64(4))
	return &store.Store{Pool: pool}, storetest.CheckCase{
		Row:  "relay/R68",
		Form: "BeginHolding",
		Lock: storetest.HeldKey(deployProgramKey(deploy.Repo, deploy.Program)),
		Write: func(ctx context.Context) string {
			_, created, err := RecordDeploy(ctx, pool, events.NewBroker(), deploy)
			return fmt.Sprintf("created=%t err=%s %s", created, storetest.CheckErr(err),
				reading(ctx, pool, "deploys", `select count(*) from deploys where program = 'renderer'`))
		},
		Change: changing(`insert into deploys (repo, program, commit_sha, deployed_at, source, recorded_by, generation, fanned_out_at)
			values ($1, 'renderer', $2, $3, 'route', '{"kind":"system","id":"deploy-test"}', 5, now())`, newer.Repo, newer.Commit, newer.DeployedAt),
		Want: "created=false err=the newest generation of the program is 5 deploys=1",
	}
}

// productionDeploysCheck: the record of the production deploys waits for the delivery program's
// lock, whose holder, another process, records run 200's deploy meanwhile. The record reads the
// candidates under the lock, finds run 200 recorded, and records nothing.
func productionDeploysCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	seedDeployRun(t, ctx, pool, 100, base, base.Add(time.Hour), DeliveryJobConclusionSuccess)
	if recorded, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings); err != nil || recorded != 1 {
		t.Fatalf("the repository's first deploys: %d, %v; want 1", recorded, err)
	}
	seedDeployRun(t, ctx, pool, 200, base, base.Add(2*time.Hour), DeliveryJobConclusionSuccess)
	return &store.Store{Pool: pool}, storetest.CheckCase{
		Row:  "relay/R69",
		Form: "BeginHolding",
		Lock: storetest.HeldKey(deployProgramKey(settings.DeployRepo, "delivery")),
		Write: func(ctx context.Context) string {
			recorded, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings)
			return fmt.Sprintf("recorded=%d err=%s %s", recorded, storetest.CheckErr(err),
				reading(ctx, pool, "deploys", `select count(*) from deploys where source = 'delivery_run'`))
		},
		Change: changing(`insert into deploys (repo, program, commit_sha, deployed_at, source, run_id, run_attempt, url, recorded_by, run_completed_at, fanned_out_at)
			select r.repo, 'delivery', r.head_sha, j.completed_at, 'delivery_run', r.run_id, r.run_attempt, r.url, '{"kind":"system","id":"delivery"}', j.completed_at, now()
			from delivery_runs r join delivery_run_jobs j on j.repo = r.repo and j.run_id = r.run_id where r.run_id = 200`),
		Want: "recorded=0 err=nil deploys=2",
	}
}

// gitHubAuthorityCheck: GitHub user 10's revocation, delivery authority-1, waits for alice's
// connection row, whose holder, another process's apply of the same delivery, claims it and ends
// the connection meanwhile. The apply's claim keeps its `on conflict do nothing` and applies
// nothing again.
func gitHubAuthorityCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `insert into github_connections (issuer, subject, state, github_user_id, github_login, access_token, refresh_token, connection_generation, token_generation)
		values ('https://issuer.example', 'alice', 'connected', 10, 'alice', $1, $2, 2, 3)`, authorityStoredAccess, authorityStoredRefresh); err != nil {
		t.Fatal(err)
	}
	in := &Intake{pool: database.Pool, events: events.NewBroker()}
	return database, storetest.CheckCase{
		Row:  "relay/R70",
		Form: "RunHolding",
		Lock: heldRow(`select 1 from github_connections where subject = 'alice' for update`),
		Write: func(ctx context.Context) string {
			applied, _, err := in.endGitHubAuthority(withDeliveryID(ctx, "authority-1"), store.GitHubAuthorityChange{GitHubUserID: 10})
			return fmt.Sprintf("applied=%t err=%s %s", applied, storetest.CheckErr(err),
				reading(ctx, database.Pool, "connection", `select state || '@' || connection_generation from github_connections where subject = 'alice'`))
		},
		Change: changing(`with claimed as (insert into applied_deliveries (delivery_id, effect) values ('authority-1', $1))
			update github_connections set state = 'reconnect_required', access_token = null, refresh_token = null,
				connection_generation = connection_generation + 1 where subject = 'alice'`, effectGitHubAuthority),
		Want: "applied=false err=nil connection=reconnect_required@3",
	}
}

// sessionGroupDeleteCheck: a delete of the Crew group waits for the session groups' lock, whose
// holder, another delete, deletes it meanwhile. The delete finds no group and answers so.
func sessionGroupDeleteCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	pool, ctx := deliveryTestPool(t)
	group := createCommittedGroup(t, ctx, pool, "Crew", "s1")
	return &store.Store{Pool: pool}, storetest.CheckCase{
		Row:  "relay/R73",
		Form: "BeginHolding",
		Lock: storetest.HeldKey(sessionGroupsKey()),
		Write: func(ctx context.Context) string {
			return "err=" + storetest.CheckErr(DeleteSessionGroup(ctx, pool, group.ID))
		},
		Change: changing(`delete from delivery_session_groups where id = $1::uuid`, group.ID),
		Want:   "err=" + ErrSessionGroupNotFound.Error(),
	}
}

// parentMoveCheck: the move of the fork-keyed row of #90 to its parent's repository waits for the
// fork's head link read lock, whose holder, a head write, finds the pull request in the fork
// itself meanwhile. The move reads where the row moves under the lock and moves nothing.
func parentMoveCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	database := storetest.Open(t)
	pool, ctx := database.Pool, t.Context()
	issue := seedHeadIssue(t, ctx, pool, 7)
	storeForkKeyedRow(t, ctx, pool, 90, "https://github.com/upstream/widgets/pull/90", "open", issue, time.Now().Add(-48*time.Hour))
	reconcile := NewReconcile(pool, nil, events.NewBroker(), NewAttributor())
	return database, storetest.CheckCase{
		Row:  "relay/R74",
		Form: "BeginHolding",
		Lock: storetest.HeldKey(refs.PullRequestHeadKey(forkRepo, 90)),
		Write: func(ctx context.Context) string {
			moved, err := reconcile.moveParentRow(ctx, parentRowCandidate{repo: forkRepo, number: 90, urlRepo: parentRepo})
			return fmt.Sprintf("moved=%t err=%s %s", moved, storetest.CheckErr(err),
				reading(ctx, pool, "parent_rows", `select count(*) from pull_request_heads where repo = $1 and number = 90`, parentRepo))
		},
		Change: changing(`update pull_request_heads set url = 'https://github.com/acme/widgets/pull/90' where repo = $1 and number = 90`, forkRepo),
		Want:   "moved=false err=nil parent_rows=0",
	}
}

// headWriteCheck: a head write that moves #7 to a new head waits for #7's head row, whose holder
// records the pull request merged meanwhile. The write reads the row under its lock and keeps the
// merge: the row stays merged at its head.
func headWriteCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	pool, ctx := deliveryTestPool(t)
	storeMarksHead(t, ctx, pool, "acme/widgets", 7, sha("a"), "open", "")
	now := time.Now()
	return &store.Store{Pool: pool}, storetest.CheckCase{
		Row:  "relay/R75",
		Form: "WaitForRefusedTry",
		Lock: heldRow(`select 1 from pull_request_heads where repo = 'acme/widgets' and number = 7 for update`),
		Write: func(ctx context.Context) string {
			err := UpsertPullRequestHead(ctx, pool, nil, PullRequestHead{Repo: "acme/widgets", Number: 7, HeadSHA: sha("b"),
				HeadRef: "topic", BaseRef: "main", State: "open", CheckedAt: &now})
			return "err=" + storetest.CheckErr(err) + " " +
				reading(ctx, pool, "head", `select state || '@' || head_sha from pull_request_heads where repo = 'acme/widgets' and number = 7`)
		},
		Change: changing(`update pull_request_heads set state = 'merged', merge_commit_sha = $1, merged_at = now() where repo = 'acme/widgets' and number = 7`, sha("d")),
		Want:   "err=nil head=merged@" + sha("a"),
	}
}

// linkedReadsCheck: an issue write that links #7 owes the merge window #7's read in its batch, and
// waits for #7's owed read row, whose holder, the merge window, records #7 merged meanwhile. The
// owed read, made again after the wait, reads #7 merged and owes nothing.
func linkedReadsCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	pool, ctx := deliveryTestPool(t)
	storeMarksHead(t, ctx, pool, "acme/widgets", 7, sha("a"), "open", "")
	if _, err := pool.Exec(ctx, `insert into pull_request_link_reads (repo, number, generation, due_at) values ('acme/widgets', 7, 1, now())`); err != nil {
		t.Fatal(err)
	}
	attributor := windowAttributor()
	issueWrite := func(ctx context.Context) error {
		for {
			tx, err := pool.Begin(ctx)
			if err != nil {
				return err
			}
			batch := store.NewWriteBatch(ctx)
			attributor.QueueLinkedReads(&batch, []string{"https://github.com/acme/widgets/pull/7"})
			if err = batch.Send(ctx, tx); err == nil {
				return tx.Commit(ctx)
			}
			_ = tx.Rollback(ctx)
			if waited, waitErr := pool.WaitForRefusedTry(ctx, err); !waited || waitErr != nil {
				return errors.Join(err, waitErr)
			}
		}
	}
	return &store.Store{Pool: pool}, storetest.CheckCase{
		Row:  "relay/R77",
		Form: "WaitForRefusedTry",
		Lock: heldRow(`select 1 from pull_request_link_reads where repo = 'acme/widgets' and number = 7 for update`),
		Write: func(ctx context.Context) string {
			err := issueWrite(ctx)
			return "err=" + storetest.CheckErr(err) + " " +
				reading(ctx, pool, "generation", `select generation from pull_request_link_reads where repo = 'acme/widgets' and number = 7`)
		},
		Change: changing(`update pull_request_heads set state = 'merged' where repo = 'acme/widgets' and number = 7`),
		Want:   "err=nil generation=1",
	}
}

// completedPullRequestCheck: the store of completed #7 waits for #7's head link read lock, whose
// holder, a head write, credits #7 to ATTR-3 meanwhile. The store reads the head row's issue under
// the lock and credits the delivery row to ATTR-3.
func completedPullRequestCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	pool, ctx := deliveryTestPool(t)
	seedAttributionIssues(t, ctx, pool, []string{"ATTR-1", "ATTR-2", "ATTR-3"}, nil)
	if _, err := pool.Exec(ctx, `
		insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source)
		values ('acme/widgets', 7, 'head-7', 'topic', 'main', 'merged', 'ATTR-1', 'title_body')`); err != nil {
		t.Fatal(err)
	}
	return &store.Store{Pool: pool}, storetest.CheckCase{
		Row:  "relay/R79",
		Form: "passHeld",
		Lock: storetest.HeldKey(refs.PullRequestHeadKey("acme/widgets", 7)),
		Write: func(ctx context.Context) string {
			err := NewAttributor().storeCompletedPullRequest(ctx, pool, completedPullRequest())
			return "err=" + storetest.CheckErr(err) + " " +
				reading(ctx, pool, "issue", `select issue_key from delivery_pull_requests where repo = 'acme/widgets' and number = 7`)
		},
		Change: changing(`update pull_request_heads set issue_key = 'ATTR-3' where repo = 'acme/widgets' and number = 7`),
		Want:   "err=nil issue=ATTR-3",
	}
}

// heldPull is the lock of acme/widgets#7's merge window rows, held by another of their writers.
var heldPull = storetest.HeldKey(windowPullKey("acme/widgets", 7))

// heldWindowRepo is the exclusive lock of acme/widgets's merge window rows, held by a writer of
// several of its pull requests.
var heldWindowRepo = storetest.HeldKey(windowRepoKey("acme/widgets", false))

// windowCheckRepo is acme/widgets as the window reconcile reads it.
var windowCheckRepo = windowRepo{full: "acme/widgets", owner: "acme", name: "widgets"}

// touchingFacts is an event's write of #7's facts row, in the holder's transaction.
var touchingFacts = changing(`update pull_request_window_facts set updated_at = clock_timestamp() where repo = 'acme/widgets' and number = 7`)

// factsOf reads one value of #7's facts row as name=value.
func factsOf(ctx context.Context, pool *store.Pool, name, value string) string {
	return reading(ctx, pool, name, `select `+value+` from pull_request_window_facts where repo = 'acme/widgets' and number = 7`)
}

// windowObservationCheck: the first observation of #7's checks at head-8 waits for #7's window
// lock, whose holder, another observation, records the same checks meanwhile. The observation's
// insert keeps its `on conflict do nothing`, reads the row it then holds, and writes nothing.
func windowObservationCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	r, db := windowRowsReconcile(t, &windowTestCI{present: true})
	first := reduceWindowChecks(nil, cistore.Summary{})
	encoded, err := json.Marshal(first)
	if err != nil {
		t.Fatal(err)
	}
	return db, storetest.CheckCase{
		Row:  "relay/R80",
		Form: "RunHolding",
		Lock: heldPull,
		Write: func(ctx context.Context) string {
			wrote, err := recordWindowObservation(ctx, r.pool, "acme/widgets", 7, "head-8", cistore.Summary{}, nil)
			return fmt.Sprintf("wrote=%t err=%s", wrote, storetest.CheckErr(err))
		},
		Change: changing(`insert into pull_request_window_checks (repo, number, head_sha, settlement, failed_checks) values ('acme/widgets', 7, 'head-8', $1, $2)`,
			encoded, first.FailedChecks()),
		Want: "wrote=false err=nil",
	}
}

// windowPullRequestEventCheck: an edit event of #7 from 1 December waits for #7's window lock,
// whose holder writes a later event of 2 December meanwhile. The event's update keeps its event
// order check and leaves the later event's head.
func windowPullRequestEventCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	r, db := windowRowsReconcile(t, &windowTestCI{present: true})
	edit := windowEnvelope{repo: "acme/widgets", p: map[string]string{"number": "7", "action": "edited", "head_sha": "head-older",
		"updated_at": "2026-12-01T00:00:00Z", "state": "open"}}
	return db, storetest.CheckCase{
		Row:  "relay/R81",
		Form: "RunHolding",
		Lock: heldPull,
		Write: func(ctx context.Context) string {
			wrote, err := recordWindowPullRequestEvent(ctx, r.pool, edit)
			return fmt.Sprintf("wrote=%t err=%s %s", wrote, storetest.CheckErr(err), factsOf(ctx, r.pool, "head", "head_sha"))
		},
		Change: changing(`update pull_request_window_facts set head_sha = 'head-newer', event_at = '2026-12-02T00:00:00Z' where repo = 'acme/widgets' and number = 7`),
		Want:   "wrote=false err=nil head=head-newer",
	}
}

// windowMergeGroupCheck: a merge group's checks_requested event waits for acme/widgets's window
// lock, whose holder, another event, records the group's head ref meanwhile. The insert's update
// keeps its check that no head ref is recorded and leaves the first.
func windowMergeGroupCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	r, db := windowRowsReconcile(t, &windowTestCI{present: true})
	if _, err := r.pool.Exec(t.Context(), `insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha) values ('acme/widgets', 'group-7', '', 'base')`); err != nil {
		t.Fatal(err)
	}
	exclusive, shared := windowRepoKey("acme/widgets", false), windowRepoKey("acme/widgets", true)
	return db, storetest.CheckCase{
		Row:  "relay/R82",
		Form: "RunHolding",
		Lock: storetest.HeldWaitLock{
			Take: func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, exclusive.Xact, exclusive.Args...)
				return err
			},
			Statement: shared.Session,
		},
		Write: func(ctx context.Context) string {
			wrote, err := recordWindowMergeGroup(ctx, r.pool, windowEnvelope{repo: "acme/widgets",
				p: map[string]string{"action": "checks_requested", "head_sha": "group-7", "head_ref": "gh-readonly-queue/main/pr-7", "base_sha": "base"}})
			return fmt.Sprintf("wrote=%t err=%s %s", wrote, storetest.CheckErr(err),
				reading(ctx, r.pool, "head_ref", `select head_ref from merge_window_merge_groups where repo = 'acme/widgets' and head_sha = 'group-7'`))
		},
		Change: changing(`update merge_window_merge_groups set head_ref = 'gh-readonly-queue/main/pr-8' where repo = 'acme/widgets' and head_sha = 'group-7'`),
		Want:   "wrote=false err=nil head_ref=gh-readonly-queue/main/pr-8",
	}
}

// windowMergeableCheck: a mergeability answer for #7, read from GitHub before an event, waits for
// #7's window lock, whose holder writes that event meanwhile. The answer's write reads the facts
// row's time under the lock, finds it newer than the read, and records nothing.
func windowMergeableCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	r, db := windowRowsReconcile(t, &windowTestCI{present: true})
	started := time.Now()
	target := windowMergeableTarget{repo: "acme/widgets", number: 7, head: "head-7", base: "main"}
	return db, storetest.CheckCase{
		Row:  "relay/R83",
		Form: "RunHolding",
		Lock: heldPull,
		Write: func(ctx context.Context) string {
			err := r.writeMergeableTarget(ctx, target, "CONFLICTING", started)
			return "err=" + storetest.CheckErr(err) + " " + factsOf(ctx, r.pool, "read", "mergeable_read_at is not null")
		},
		Change: touchingFacts,
		Want:   "err=nil read=false",
	}
}

// windowQueueFailureCheck: the merge queue read of acme/widgets fails, and its mark of the queued
// pull requests unread waits for acme/widgets's window lock, whose holder, an event, dequeues #7
// meanwhile. The mark keeps its check that a pull request is queued and marks nothing.
func windowQueueFailureCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	if _, err := writeWindowFacts(ctx, r.pool, "acme/widgets", 7, "head-7", false, func(pgx.Tx) (bool, error) { return true, nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `update pull_request_window_facts set queued = true where repo = 'acme/widgets' and number = 7`); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.queueRefused = true
	fake.mu.Unlock()
	return &store.Store{Pool: r.pool}, storetest.CheckCase{
		Row:  "relay/R84",
		Form: "RunHolding",
		Lock: heldWindowRepo,
		Write: func(ctx context.Context) string {
			_, err := r.readQueue(ctx, windowCheckRepo, &windowPassCost{})
			return "pgerr=" + pgCode(err) + " " + factsOf(ctx, r.pool, "unread_queue", fmt.Sprintf("'%s' = any(unread)", mergewindow.UnreadQueue))
		},
		Change: changing(`update pull_request_window_facts set queued = false, queue_request = null where repo = 'acme/widgets' and number = 7`),
		Want:   "pgerr=none unread_queue=false",
	}
}

// approvalCheckAsksCheck: the answer to #7's approval check ask of 1 December waits for
// acme/widgets's window lock, whose holder asks again meanwhile. The answer keeps its check of the
// ask's time and leaves the new ask standing.
func approvalCheckAsksCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	r, db := windowRowsReconcile(t, &windowTestCI{present: true})
	if _, err := r.pool.Exec(t.Context(), `update pull_request_window_facts set approval_check_asked_at = $1
		where repo = 'acme/widgets' and number = 7`, approvalCheckAskedAt); err != nil {
		t.Fatal(err)
	}
	asks := windowApprovalCheckAsks{numbers: []int{7}, at: []time.Time{approvalCheckAskedAt}}
	return db, storetest.CheckCase{
		Row:  "relay/R85",
		Form: "RunHolding",
		Lock: heldWindowRepo,
		Write: func(ctx context.Context) string {
			err := r.answerApprovalCheckAsks(ctx, "acme/widgets", asks, &windowPassCost{})
			return "err=" + storetest.CheckErr(err) + " " + factsOf(ctx, r.pool, "asked", "approval_check_asked_at is not null")
		},
		Change: changing(`update pull_request_window_facts set approval_check_asked_at = clock_timestamp() where repo = 'acme/widgets' and number = 7`),
		Want:   "err=nil asked=true",
	}
}

// windowMarkUnreadCheck: the mark of #7's state unread, after a read that began before an event,
// waits for #7's window lock, whose holder writes that event meanwhile. The mark reads the facts
// row's time under the lock, finds it newer than the read, and marks nothing.
func windowMarkUnreadCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	r, db := windowRowsReconcile(t, &windowTestCI{present: true})
	started := time.Now()
	return db, storetest.CheckCase{
		Row:  "relay/R86",
		Form: "RunHolding",
		Lock: heldPull,
		Write: func(ctx context.Context) string {
			marked, err := r.markUnread(ctx, windowCheckRepo, 7, started, "GitHub answered no pull request", mergewindow.UnreadState)
			return fmt.Sprintf("marked=%t err=%s", marked, storetest.CheckErr(err))
		},
		Change: touchingFacts,
		Want:   "marked=false err=nil",
	}
}

// windowClaimRetryCheck: a failed read of #20's head owes the merge window a retry of its claim,
// which waits for #20's head link read lock, whose holder, a head write, records #20 closed
// meanwhile. The retry reads the head row under the lock and owes nothing for a closed pull request.
func windowClaimRetryCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	const repo = "acme/widgets"
	const number = 20
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	ctx := t.Context()
	seedWindowRepository(t, ctx, r.pool)
	seedLinkIssues(t, ctx, r.pool, 1)
	a := windowAttributor().WithMergeBotClaims([]string{repo})
	r.WithHeads(a, nil).WithEveryPullRequest([]string{repo})
	first := windowTestStart.Truncate(time.Second)
	pull := linkTestPull(number, "fix: see LINK-1")
	pull["body"], pull["updated_at"] = "Dispatch: LINK-1", first.Format(time.RFC3339)
	fake.mu.Lock()
	fake.rest[number] = pull
	fake.mu.Unlock()
	if err := a.RefreshPullRequestHead(ctx, r.pool, r.github, nil, nil, repo, number, first); err != nil {
		t.Fatal(err)
	}
	if _, err := r.pool.Exec(ctx, `delete from pull_request_link_reads where repo = $1 and number = $2`, repo, number); err != nil {
		t.Fatal(err)
	}
	fake.mu.Lock()
	fake.restRefused = true
	fake.mu.Unlock()
	failed := first.Add(time.Second)
	next := windowGitHubPull{Number: number, Head: "head-20", HeadRef: "branch-20", BaseRef: "main", UpdatedAt: &failed}
	return &store.Store{Pool: r.pool}, storetest.CheckCase{
		Row:  "relay/R87",
		Form: "RunHolding",
		Lock: storetest.HeldKey(refs.PullRequestHeadKey(repo, number)),
		Write: func(ctx context.Context) string {
			_ = r.headRow(ctx, windowCheckRepo, next, true, true, new(windowPassCost))
			return reading(ctx, r.pool, "owed", `select exists (select from pull_request_link_reads where repo = lower($1) and number = $2)`, repo, number)
		},
		Change: changing(`update pull_request_heads set state = 'closed' where repo = $1 and number = $2`, repo, number),
		Want:   "owed=false",
	}
}

// parkLinkReadsCheck: the park of #30's link read, whose pull request no head row holds, waits for
// #30's head link read lock, whose holder, a head write, records #30 open meanwhile. The park reads
// the parkable reads under the lock, finds #30's no longer parkable, and leaves it due.
func parkLinkReadsCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	r, db := windowRowsReconcile(t, &windowTestCI{present: true})
	if _, err := r.pool.Exec(t.Context(), `insert into pull_request_link_reads (repo, number, generation, due_at) values ('acme/widgets', 30, 1, now())`); err != nil {
		t.Fatal(err)
	}
	return db, storetest.CheckCase{
		Row:  "relay/R88",
		Form: "BeginHolding",
		Lock: storetest.HeldKey(refs.PullRequestHeadKey("acme/widgets", 30)),
		Write: func(ctx context.Context) string {
			parked, err := r.parkHolding(ctx, windowCheckRepo, []int64{30})
			return fmt.Sprintf("parked=%t err=%s %s", parked, storetest.CheckErr(err),
				reading(ctx, r.pool, "due", `select due_at < 'infinity' from pull_request_link_reads where repo = 'acme/widgets' and number = 30`))
		},
		Change: changing(`insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at, checked_at)
			values ('acme/widgets', 30, 'head-30', 'topic', 'main', 'open', now(), now())`),
		Want: "parked=true err=nil due=true",
	}
}

// checksFailureCheck: the keep of a failed read of #7's checks at head-7, against the checks row's
// version it read, waits for #7's window lock, whose holder, an observation, writes the checks row
// meanwhile. The keep compares the version under the lock, finds it moved, and marks nothing
// unread.
func checksFailureCheck(t *testing.T) (*store.Store, storetest.CheckCase) {
	r, db := windowRowsReconcile(t, &windowTestCI{present: true})
	held, err := r.windowChecksVersion(t.Context(), windowCheckRepo, 7, "head-7")
	if err != nil || !held.found {
		t.Fatalf("the checks row's version: %+v, %v; want the row", held, err)
	}
	return db, storetest.CheckCase{
		Row:  "relay/R89",
		Form: "RunHolding",
		Lock: heldPull,
		Write: func(ctx context.Context) string {
			err := r.keepChecksFailure(ctx, windowCheckRepo, 7, "head-7", held, "the checks read failed")
			return "err=" + storetest.CheckErr(err) + " " +
				reading(ctx, r.pool, "unread", `select unread from pull_request_window_checks where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`)
		},
		Change: changing(`update pull_request_window_checks set version = coalesce(version, 0) + 1, updated_at = now()
			where repo = 'acme/widgets' and number = 7 and head_sha = 'head-7'`),
		Want: "err=nil unread=false",
	}
}
