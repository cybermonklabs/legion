//go:build testhooks

package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const lockedPullRequest = 153

type lockedState struct {
	name                         string
	named, headStored, delivered bool
}

type lockedRig struct {
	*itemProtectionRig
	stored DeliveryRun
}

func newLockedRig(t *testing.T, state lockedState) *lockedRig {
	t.Helper()
	r := &lockedRig{itemProtectionRig: newItemProtectionRig(t)}
	started := firstSourceMerged.Add(-time.Hour)
	r.stored = changeTestRun(lockedPullRequest, DeliveryRunKindPRChecks, started, started)
	r.stored.Repo, r.stored.HeadSHA = gadgetsRepo, firstSourceHead(lockedPullRequest)
	if state.named {
		r.stored.PRNumber = new(lockedPullRequest)
	}
	seed := []lockedWrite{storesRun, storesJobs}
	if state.headStored {
		seed = append([]lockedWrite{storesHead}, seed...)
	}
	if state.delivered {
		seed = append(seed, delivers(r.away))
	}
	for _, write := range seed {
		if err := write.run(r.ctx, r, r.pool); err != nil {
			t.Fatalf("seed %s: %v", write.name, err)
		}
	}
	return r
}

type lockedWrite struct {
	name, between string
	run           func(context.Context, *lockedRig, *store.Pool) error
}

const changeLogHeld = `select pg_advisory_xact_lock(6900, 0)`

var (
	storesRun = lockedWrite{
		name: "the run's update", between: fmt.Sprintf(`select 1 from delivery_runs where run_id = %d for update`, lockedPullRequest),
		run: func(ctx context.Context, r *lockedRig, pool *store.Pool) error { return UpsertRun(ctx, pool, r.stored) },
	}
	storesNewRun = lockedWrite{
		name: "another run of its commit", between: changeLogHeld,
		run: func(ctx context.Context, r *lockedRig, pool *store.Pool) error {
			run := r.stored
			run.RunID++
			return UpsertRun(ctx, pool, run)
		},
	}
	storesJobs = lockedWrite{
		name: "the run's jobs", between: fmt.Sprintf(`select 1 from delivery_run_jobs where run_id = %d for update`, lockedPullRequest),
		run: func(ctx context.Context, r *lockedRig, pool *store.Pool) error {
			return UpsertRunJobs(ctx, pool, gadgetsRepo, lockedPullRequest, nil, []DeliveryRunJob{{
				Repo: gadgetsRepo, RunID: lockedPullRequest, Name: "unit", StartedAt: &r.stored.StartedAt, CompletedAt: r.stored.CompletedAt,
			}}, JobsListing{})
		},
	}
	storesHead = lockedWrite{
		name: "its first head", between: fmt.Sprintf(`select pg_advisory_xact_lock_shared(%d, %s)`, store.ValueLockNamespace,
			store.ValueLockKey("pull_request_items", fmt.Sprintf("'%s#%d'", gadgetsRepo, lockedPullRequest))),
		run: func(ctx context.Context, r *lockedRig, pool *store.Pool) error {
			head := unattributedHead(gadgetsRepo, lockedPullRequest)
			head.HeadSHA = r.stored.HeadSHA
			return UpsertPullRequestHead(ctx, pool, nil, head)
		},
	}
)

func delivers(issue string) lockedWrite {
	return lockedWrite{name: "its delivery", between: changeLogHeld, run: deliveryOf(lockedPullRequest, issue)}
}

func deliveryOf(number int, issue string) func(context.Context, *lockedRig, *store.Pool) error {
	return func(ctx context.Context, r *lockedRig, pool *store.Pool) error {
		return UpsertPullRequest(ctx, pool, DeliveryPullRequest{
			Repo: gadgetsRepo, Number: number, Title: "the work", URL: firstSourceURL(number), Author: "octocat",
			IssueKey: &issue, MergedAt: &firstSourceMerged, Attribution: ownHead(gadgetsRepo, AttributionInputs{}),
		})
	}
}

func (r *lockedRig) keys(t *testing.T) string {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `
		select format('head: %s', issue_key) from pull_request_heads where number = $1
		union all select format('delivery: %s %s', issue_key, target_project_keys) from delivery_pull_requests where number = $1
		union all select format('item: %s %s', item_claim_issue_keys, target_project_keys) from pull_request_items where number = $1
		union all select format('commit: %s %s', head_sha, target_project_keys) from pull_request_item_heads where number = $1
		union all select format('run: %s %s', run_id, target_project_keys) from delivery_runs
		union all select format('job: %s %s', run_id, target_project_keys) from delivery_run_jobs
		union all select format('deploy: %s %s', run_id, target_project_keys) from deploys
		union all select format('group: %s %s', head_sha, target_project_keys) from merge_window_merge_groups
		union all select format('staging: %s %s', sha, target_project_keys) from merge_bot_stagings
		union all select format('marks: %s', count(*)) from pull_request_item_claim_marks
		order by 1`, lockedPullRequest)
	if err != nil {
		t.Fatalf("read the keys: %v", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the keys: %v", err)
	}
	return strings.Join(keys, "\n")
}

// A third session holds the first write between two of its locks and lets it go once the second write waits. The keys
// afterwards are those that the same two writes leave one after the other.
func TestTwoWritesAboutAPullRequestCrossWithoutADeadlock(t *testing.T) {
	t.Parallel()
	for _, state := range []lockedState{
		{name: "a run that names it", named: true, headStored: true},
		{name: "a run of its commit alone", headStored: true},
		{name: "a run that names it and nothing else", named: true},
		{name: "a stored delivery and a run that names it", named: true, headStored: true, delivered: true},
		{name: "a stored delivery and a run of its commit alone", headStored: true, delivered: true},
	} {
		others := []lockedWrite{storesRun, storesNewRun, storesJobs}
		if !state.headStored {
			others = append(others, storesHead)
		}
		for _, other := range others {
			for _, deliveryFirst := range []bool{true, false} {
				order := other.name + " before its delivery"
				if deliveryFirst {
					order = "its delivery before " + other.name
				}
				t.Run(state.name+"/"+order, func(t *testing.T) {
					t.Parallel()
					crossed, sequence := newLockedRig(t, state), newLockedRig(t, state)
					for _, r := range []*lockedRig{crossed, sequence} {
						r.stored.CompletedAt = &firstSourceMerged
					}
					first, second := other, delivers(crossed.own)
					if deliveryFirst {
						first, second = second, first
					}
					if !crossLockedWrites(t, crossed, first, second) {
						t.Fatalf("%s ended before %s, so the two did not cross", second.name, first.name)
					}
					for _, write := range []lockedWrite{first, second} {
						if err := write.run(sequence.ctx, sequence, sequence.pool); err != nil {
							t.Fatalf("%s, in sequence: %v", write.name, err)
						}
					}
					if got, want := crossed.keys(t), sequence.keys(t); got != want {
						t.Errorf("the keys after both:\n%s\nwant those of the sequence:\n%s", got, want)
					}
				})
			}
		}
	}
}

// A run of a merge group or of a staging names no pull request, and has those of the group or the staging. So a delivery
// reaches it after it has taken the change log. A write of the run or of its jobs takes the change log last.
func TestADeliveryAndTheRunsOfItsMergeGroupsDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const run = int64(701)
	group, behind, staged, onLanded := sha("1"), sha("2"), sha("3"), sha("4")
	for _, joined := range []struct {
		name, commit string
		has          bool
	}{
		{"its merge group", group, true}, {"the group behind its own", behind, true}, {"its staging", staged, true},
		{"the group on its own commit, which has landed", onLanded, false},
	} {
		runOf := func(r *lockedRig, id int64) DeliveryRun {
			of := r.stored
			of.RunID, of.PRNumber, of.HeadSHA = id, nil, joined.commit
			return of
		}
		jobs := lockedWrite{
			name: "the jobs of a run of " + joined.name, between: fmt.Sprintf(`select 1 from delivery_run_jobs where run_id = %d for update`, run),
			run: func(ctx context.Context, r *lockedRig, pool *store.Pool) error {
				return UpsertRunJobs(ctx, pool, gadgetsRepo, run, nil, []DeliveryRunJob{{
					Repo: gadgetsRepo, RunID: run, Name: "unit", StartedAt: &r.stored.StartedAt, CompletedAt: r.stored.CompletedAt,
				}}, JobsListing{})
			},
		}
		first := lockedWrite{name: "the first write of a run of " + joined.name, between: changeLogHeld, run: func(ctx context.Context, r *lockedRig, pool *store.Pool) error {
			return UpsertRun(ctx, pool, runOf(r, run+1))
		}}
		others := []lockedWrite{jobs, first}
		if !joined.has {
			others = []lockedWrite{first}
		}
		for _, other := range others {
			for _, deliveryFirst := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, the delivery first %t", other.name, deliveryFirst), func(t *testing.T) {
					t.Parallel()
					rig := func() *lockedRig {
						r := newLockedRig(t, lockedState{headStored: true})
						claimMarkExec(t, r.pool, `insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha)
							values ($1::text, $2::text, 'gh-readonly-queue/main/pr-' || $3::integer || '-base', 'base'), ($1, $4::text, 'gh-readonly-queue/main/pr-9-' || $2, $2)`,
							gadgetsRepo, group, lockedPullRequest, behind)
						claimMarkExec(t, r.pool, `insert into merge_bot_stagings (repo, id, group_id, base_sha, members, commits, sha, ended_at)
							values ($1, gen_random_uuid(), gen_random_uuid(), 'base', jsonb_build_array(jsonb_build_object('number', $2::integer, 'lower', '[]'::jsonb)), '[]', $3, now())`,
							gadgetsRepo, lockedPullRequest, staged)
						if !joined.has {
							claimMarkExec(t, r.pool, `insert into repository_default_branches (repo, default_branch, read_at) values ($1, 'main', now())`, gadgetsRepo)
							claimMarkExec(t, r.pool, `insert into branch_commits (repo, branch, sha, on_branch) values ($1, 'main', $2, true)`, gadgetsRepo, r.stored.HeadSHA)
							claimMarkExec(t, r.pool, `insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha)
								values ($1, $2, 'gh-readonly-queue/main/pr-9-landed', $3)`, gadgetsRepo, onLanded, r.stored.HeadSHA)
						}
						if err := UpsertRun(r.ctx, r.pool, runOf(r, run)); err != nil {
							t.Fatal(err)
						}
						if err := jobs.run(r.ctx, r, r.pool); err != nil {
							t.Fatal(err)
						}
						r.stored.CompletedAt = &firstSourceMerged
						return r
					}
					crossed, sequence := rig(), rig()
					one, two := other, delivers(crossed.own)
					if deliveryFirst {
						one, two = two, one
					}
					before := crossed.keys(t)
					if !crossLockedWrites(t, crossed, one, two) {
						t.Fatalf("%s ended before %s, so the two did not cross", two.name, one.name)
					}
					for _, write := range []lockedWrite{one, two} {
						if err := write.run(sequence.ctx, sequence, sequence.pool); err != nil {
							t.Fatalf("%s, in sequence: %v", write.name, err)
						}
					}
					got, want := crossed.keys(t), sequence.keys(t)
					if got != want {
						t.Errorf("the keys after both:\n%s\nwant those of the sequence:\n%s", got, want)
					}
					if row := fmt.Sprintf("run: %d ", run); joined.has && keyLine(got, row) == keyLine(before, row) {
						t.Errorf("the delivery left the run its keys %q, so it did not reach it", keyLine(got, row))
					}
				})
			}
		}
	}
}

func keyLine(keys, prefix string) string {
	for line := range strings.Lines(keys) {
		if strings.HasPrefix(line, prefix) {
			return line
		}
	}
	return ""
}

// The commit of a pull request has landed, and the merge group of another one stands on it. That group has nothing of the
// first pull request, so a delivery of the first ends while another session holds the group, and leaves it its keys.
func TestADeliveryLeavesTheGroupOnItsLandedCommitAlone(t *testing.T) {
	t.Parallel()
	const ofGroup = 9
	r := newLockedRig(t, lockedState{headStored: true})
	if err := deliveryOf(ofGroup, r.own)(r.ctx, r, r.pool); err != nil {
		t.Fatal(err)
	}
	storeWholeReadNamingNothing(t, r.ctx, r.pool, gadgetsRepo, ofGroup)
	claimMarkExec(t, r.pool, `insert into repository_default_branches (repo, default_branch, read_at) values ($1, 'main', now())`, gadgetsRepo)
	claimMarkExec(t, r.pool, `insert into branch_commits (repo, branch, sha, on_branch) values ($1, 'main', $2, true)`, gadgetsRepo, r.stored.HeadSHA)
	claimMarkExec(t, r.pool, `insert into merge_window_merge_groups (repo, head_sha, head_ref, base_sha)
		values ($1, $2, 'gh-readonly-queue/main/pr-' || $3::integer || '-landed', $4)`, gadgetsRepo, sha("4"), ofGroup, r.stored.HeadSHA)
	before := keyLine(r.keys(t), "group: ")
	holder, err := r.pool.Begin(r.ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if tag, err := holder.Exec(r.ctx, `select 1 from merge_window_merge_groups where head_sha = $1 for update`, sha("4")); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("hold the group: %d rows, %v", tag.RowsAffected(), err)
	}
	writer, pid := crossingPool(t, r.pool, nil, leavesTheCycle)
	landed, done := delivers(r.own), make(chan error, 1)
	go func() { done <- landed.run(r.ctx, r, writer) }()
	err, ended := storetest.WaitForQueuedBehind(t, holder, pid, done)
	if !ended {
		t.Fatal("the delivery of the landed pull request waits for the group on its commit")
	}
	if err != nil {
		t.Fatal(err)
	}
	if after := keyLine(r.keys(t), "group: "); before == "" || after != before {
		t.Errorf("the group on the landed commit has %q, want %q", after, before)
	}
}

// Until it ends, a transaction that stored a row about a number without an item holds the lock on that number.
func TestAWriteBehindAnOpenTransactionThatNamesItsPullRequestEnds(t *testing.T) {
	t.Parallel()
	for _, write := range []lockedWrite{storesHead, delivers("GDGT-501")} {
		t.Run(write.name, func(t *testing.T) {
			t.Parallel()
			r := newLockedRig(t, lockedState{})
			open, err := r.pool.Begin(r.ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = open.Rollback(context.Background()) }()
			if _, err := open.Exec(r.ctx, storesHead.between); err != nil {
				t.Fatal(err)
			}
			var held *store.HoldEndedError
			if err := write.run(r.ctx, r, r.pool); !store.ReadSQLState(err).Is(pgerrcode.LockNotAvailable) && !errors.As(err, &held) {
				t.Fatalf("%s behind an open transaction ends with %v, want the end of its lock wait, which its caller tries again", write.name, err)
			}
			if err := open.Rollback(r.ctx); err != nil {
				t.Fatal(err)
			}
			if err := write.run(r.ctx, r, r.pool); err != nil {
				t.Errorf("%s once that transaction has ended: %v", write.name, err)
			}
		})
	}
}

// The bound of the wait for a number ends with that wait.
func TestTheLocksAheadLeaveNoBoundBehind(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	for name, take := range map[string]func(pgx.Tx) error{
		"a head": func(tx pgx.Tx) error {
			return lockHeadCommits(ctx, tx, crossingHead(gadgetsRepo, 7, "GDGT-1", formerH0, formerHeadsAt(0)))
		},
		"a delivery": func(tx pgx.Tx) error {
			return lockPullRequestRows(ctx, tx, PullRequestKey{Repo: gadgetsRepo, Number: 7})
		},
	} {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		bounds := func() (bounds [2]string) {
			t.Helper()
			if err := tx.QueryRow(ctx, `select current_setting('lock_timeout'), current_setting('statement_timeout')`).Scan(&bounds[0], &bounds[1]); err != nil {
				t.Fatal(err)
			}
			return bounds
		}
		before := bounds()
		if err := take(tx); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if after := bounds(); after != before {
			t.Errorf("%s: the bounds after the locks are %v, want %v", name, after, before)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

func crossLockedWrites(t *testing.T, r *lockedRig, first, second lockedWrite) bool {
	t.Helper()
	writer := func(write lockedWrite) crossingWriter {
		return crossingWriter{write.name, func(ctx context.Context, pool *store.Pool) error { return write.run(ctx, r, pool) }}
	}
	return crossBehindALock(t, r.pool, first.between, writer(first), writer(second))
}

// Two production deploys are recorded in the order in which their runs completed. That is not the order of the runs' ids,
// nor of their commits. The recorder is held between the two.
func TestADeployRecorderAndTheWritesAboutItsRunsDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const completedLast, completedFirst = int64(401), int64(402)
	pushed := strings.Repeat("e", 40)
	deployRun := func(r *lockedRig, id int64, named bool) DeliveryRun {
		done := firstSourceMerged.Add(time.Duration(500-id) * time.Minute)
		commits := map[int64]string{completedLast: r.stored.HeadSHA, completedFirst: pushed}
		if named {
			commits = map[int64]string{completedLast: strings.Repeat("c", 40), completedFirst: strings.Repeat("d", 40)}
		}
		run := DeliveryRun{
			Repo: gadgetsRepo, RunID: id, Kind: DeliveryRunKindDeploy, HeadSHA: commits[id], HeadCommitAt: firstSourceMerged,
			StartedAt: firstSourceMerged, CreatedAt: &firstSourceMerged, CompletedAt: &done,
			URL: fmt.Sprintf("https://github.com/%s/actions/runs/%d", gadgetsRepo, id), HeadBranch: new("main"), Event: new("push"),
		}
		if named {
			run.PRNumber = new(lockedPullRequest)
		}
		return run
	}
	jobs := func(ctx context.Context, pool *store.Pool, run DeliveryRun) error {
		success := DeliveryJobConclusionSuccess
		return UpsertRunJobs(ctx, pool, gadgetsRepo, run.RunID, nil, []DeliveryRunJob{{
			Repo: gadgetsRepo, RunID: run.RunID, Name: "release", StartedAt: &firstSourceMerged, CompletedAt: run.CompletedAt, Conclusion: &success,
		}}, ListedAfterEnd(nil))
	}
	for _, named := range []bool{true, false} {
		rig := func(t *testing.T) (r *lockedRig, recorder crossingWriter) {
			t.Helper()
			r = newLockedRig(t, lockedState{named: named, headStored: true})
			settings, err := PutSettings(r.ctx, r.pool, DeliverySettings{
				DeployRepo: gadgetsRepo, DeployWorkflowPath: ".github/workflows/deploy.yml", ProductionJobNames: []string{"release"},
				PRChecksWorkflowPath: ".github/workflows/pr-checks.yml", PopulationAuthors: []string{"octocat"},
			}, model.Actor{Kind: "system", ID: "test"})
			if err != nil {
				t.Fatal(err)
			}
			push := unattributedHead(gadgetsRepo, lockedPullRequest)
			at := formerHeadsAt(20)
			push.HeadSHA, push.Before, push.FromEvent, push.EventAt, push.CheckedAt = pushed, r.stored.HeadSHA, true, &at, &at
			if err := UpsertPullRequestHead(r.ctx, r.pool, nil, push); err != nil {
				t.Fatal(err)
			}
			for _, id := range []int64{completedLast, completedFirst} {
				run := deployRun(r, id, named)
				if err := UpsertRun(r.ctx, r.pool, run); err != nil {
					t.Fatal(err)
				}
				if err := jobs(r.ctx, r.pool, run); err != nil {
					t.Fatal(err)
				}
			}
			return r, crossingWriter{"the recorder", func(ctx context.Context, pool *store.Pool) error {
				recorded, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings)
				if err == nil && recorded != 2 {
					return fmt.Errorf("%d deploys were recorded, want 2", recorded)
				}
				return err
			}}
		}
		for _, other := range []struct {
			name string
			at   statementMatch
			run  func(context.Context, *lockedRig, *store.Pool) error
		}{
			{"the delivery", statementWith("insert into delivery_pull_requests"), func(ctx context.Context, r *lockedRig, pool *store.Pool) error {
				return delivers(r.own).run(ctx, r, pool)
			}},
			{"the update of a run", nil, func(ctx context.Context, r *lockedRig, pool *store.Pool) error {
				run := deployRun(r, completedLast, named)
				run.Event = new("workflow_dispatch")
				return UpsertRun(ctx, pool, run)
			}},
			{"the jobs of a run", committing, func(ctx context.Context, r *lockedRig, pool *store.Pool) error {
				return jobs(ctx, pool, deployRun(r, completedLast, named))
			}},
		} {
			for _, recorderFirst := range []bool{true, false} {
				t.Run(fmt.Sprintf("%s, the runs name the pull request %t, the recorder first %t", other.name, named, recorderFirst), func(t *testing.T) {
					t.Parallel()
					crossed, recorder := rig(t)
					sequence, inSequence := rig(t)
					write := crossingWriter{other.name, func(ctx context.Context, pool *store.Pool) error { return other.run(ctx, crossed, pool) }}
					switch {
					case recorderFirst:
						runCrossing(t, crossed.pool, recorder, func(sql string, args []any) bool {
							return strings.Contains(sql, "insert into deploys") && slices.ContainsFunc(args, func(arg any) bool {
								id, ok := arg.(*int64)
								return ok && id != nil && *id == completedLast
							})
						}, write)
					case other.at == nil:
						crossLockedWrites(t, crossed, lockedWrite{name: other.name, between: changeLogHeld, run: other.run}, lockedWrite{
							name: recorder.name, run: func(ctx context.Context, _ *lockedRig, pool *store.Pool) error { return recorder.run(ctx, pool) },
						})
					default:
						runCrossing(t, crossed.pool, write, other.at, recorder)
					}
					if err := other.run(sequence.ctx, sequence, sequence.pool); err != nil {
						t.Fatal(err)
					}
					if err := inSequence.run(sequence.ctx, sequence.pool); err != nil {
						t.Fatal(err)
					}
					if got, want := crossed.keys(t), sequence.keys(t); got != want {
						t.Errorf("the keys after both:\n%s\nwant those of the sequence:\n%s", got, want)
					}
				})
			}
		}
	}
}

var enqueuedEvent = fmt.Sprintf(`{"kind":"pr","action":"enqueued","repo":%q,"number":"%d","head_sha":%q}`,
	gadgetsRepo, lockedPullRequest, firstSourceHead(lockedPullRequest))

func reviewEvent(id int) string {
	head := firstSourceHead(lockedPullRequest)
	return fmt.Sprintf(`{"kind":"review","action":"submitted","repo":%q,"number":"%d","head_sha":%q,"author":"alice",
		"review_id":"%d","state":"approved","commit_id":%q,"submitted_at":"2026-01-01T00:00:00Z"}`, gadgetsRepo, lockedPullRequest, head, id, head)
}

func storeWindowEvent(ctx context.Context, pool *store.Pool, payload string) error {
	source := windowSource{repo: gadgetsRepo}
	if err := json.Unmarshal([]byte(payload), &source.fields); err != nil {
		return err
	}
	source.p = flatPayload(source.fields)
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return writeWindowSource(ctx, tx, legacyCheckRuns{}, source, nil)
	})
}

func (r *lockedRig) requireTheKeysOfTheItem(t *testing.T, atLeast int) {
	t.Helper()
	var stored, others int
	if err := r.pool.QueryRow(r.ctx, `
		with stored as (
			select number, target_project_keys from pull_request_window_facts union all select number, target_project_keys from pull_request_reviews
			union all select number, target_project_keys from merge_window_events
		)
		select count(*), count(*) filter (where s.target_project_keys is distinct from i.target_project_keys)
		from stored s join pull_request_items i on i.repo = $1 and i.number = s.number`, gadgetsRepo).Scan(&stored, &others); err != nil {
		t.Fatalf("read the keys of the stored rows: %v", err)
	}
	if stored < atLeast || others != 0 {
		t.Errorf("%d rows are stored about the pull requests, %d of them with other keys than the item, want at least %d and none", stored, others, atLeast)
	}
}

// Most of these writes are inserts that meet their stored row. The stamp of each locks the item, also where the row stays
// as it is, and the writes of the delivery move that item from one issue to the other.
func TestManyWritesAboutAPullRequestThatMovesDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const rounds = 25
	r := newLockedRig(t, lockedState{named: true, headStored: true, delivered: true})
	pool := wideTestPool(t, r.pool)
	again := func(write lockedWrite) func(int) error {
		return func(int) error { return write.run(r.ctx, r, pool) }
	}
	moves := func(first, second string) func(int) error {
		return func(round int) error { return delivers([]string{first, second}[round%2]).run(r.ctx, r, pool) }
	}
	writers := []struct {
		name  string
		write func(round int) error
	}{
		{"a move", moves(r.own, r.away)},
		{"a move the other way", moves(r.away, r.own)},
		{"a review", func(round int) error { return storeWindowEvent(r.ctx, pool, reviewEvent(round+1)) }},
		{"an event of the pull request", func(int) error { return storeWindowEvent(r.ctx, pool, enqueuedEvent) }},
		{"its head", again(storesHead)},
		{"a run", again(storesRun)},
		{"another run", again(storesNewRun)},
		{"the jobs", again(storesJobs)},
	}
	failures := make([]error, len(writers))
	var writing sync.WaitGroup
	stop := make(chan struct{})
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		for {
			select {
			case <-stop:
				return
			case <-time.After(150 * time.Millisecond):
			}
			rows, err := r.pool.Query(r.ctx, `select a.pid, a.state, coalesce(a.wait_event_type || '/' || a.wait_event, ''), now() - a.query_start, pg_blocking_pids(a.pid)::text,
				(select string_agg(l.locktype || ':' || l.mode || ':' || coalesce(l.relation::regclass::text, '') || ':' || l.granted, ' ') from pg_locks l where l.pid = a.pid and (not l.granted or l.locktype in ('tuple', 'advisory'))),
				left(regexp_replace(a.query, '\s+', ' ', 'g'), 700)
				from pg_stat_activity a where a.datname = current_database() and a.xact_start < now() - interval '120 milliseconds' and a.pid <> pg_backend_pid()`)
			if err != nil {
				t.Logf("WATCH %v", err)
				continue
			}
			for rows.Next() {
				values, _ := rows.Values()
				t.Logf("WATCH %v", values)
			}
			rows.Close()
			t.Log("WATCH --")
		}
	}()
	for place, writer := range writers {
		writing.Go(func() {
			for round := range rounds {
				if err := writer.write(round); err != nil {
					failures[place] = fmt.Errorf("%s, round %d: %w", writer.name, round, err)
					var refused *pgconn.PgError
					if errors.As(err, &refused) {
						t.Logf("WATCH REFUSED %s: detail %s\nwhere %s", writer.name, refused.Detail, refused.Where)
					}
					return
				}
			}
		})
	}
	writing.Wait()
	close(stop)
	<-watched
	if err := errors.Join(failures...); err != nil {
		t.Fatal(err)
	}
	r.requireTheKeysOfTheItem(t, 3)
}

// A write of the merge window changes the facts of a pull request, whose stored keys it keeps, and then stores another
// row about one, whose stamp locks the item. A delivery locks the item first and changes the facts after it.
func TestAWindowWriteAndADeliveryDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const behind = lockedPullRequest + 7
	head := firstSourceHead(lockedPullRequest)
	event := func(payload string) func(*testing.T) func(context.Context, *store.Pool) error {
		return func(*testing.T) func(context.Context, *store.Pool) error {
			return func(ctx context.Context, pool *store.Pool) error { return storeWindowEvent(ctx, pool, payload) }
		}
	}
	for _, row := range []struct {
		name  string
		write func(*testing.T) func(context.Context, *store.Pool) error
		moves func(*lockedRig) lockedWrite
	}{
		{"a review", event(reviewEvent(12)),
			func(r *lockedRig) lockedWrite { return delivers(r.own) }},
		{"an event of the pull request", event(enqueuedEvent),
			func(r *lockedRig) lockedWrite { return delivers(r.own) }},
		{"the read of the queue", func(t *testing.T) func(context.Context, *store.Pool) error {
			reconcile, fake := newWindowTestReconcile(t, &windowTestCI{present: true}, gadgetsRepo)
			entry := func(number, position int) any {
				return map[string]any{"headCommit": map[string]any{"oid": sha(fmt.Sprint(position))}, "position": position, "state": "AWAITING_CHECKS",
					"pullRequest": map[string]any{"number": number, "headRefOid": firstSourceHead(number)}}
			}
			fake.mu.Lock()
			fake.queue = []any{entry(lockedPullRequest, 1), entry(behind, 2)}
			fake.mu.Unlock()
			return func(ctx context.Context, pool *store.Pool) error {
				reconcile.pool = pool
				owner, name, _ := strings.Cut(gadgetsRepo, "/")
				_, err := reconcile.readWindowQueue(ctx, windowRepo{full: gadgetsRepo, owner: owner, name: name}, &windowPassCost{}, true)
				return err
			}
		}, func(*lockedRig) lockedWrite {
			return lockedWrite{name: "a write about both queued pull requests", between: changeLogHeld, run: func(ctx context.Context, _ *lockedRig, pool *store.Pool) error {
				return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
					if err := lockPullRequestRows(ctx, tx, PullRequestKey{gadgetsRepo, lockedPullRequest}, PullRequestKey{gadgetsRepo, behind}); err != nil {
						return err
					}
					if _, err := tx.Exec(ctx, changeLogHeld); err != nil {
						return err
					}
					_, err := tx.Exec(ctx, `update pull_request_window_facts set updated_at = now() where repo = $1 and number = $2`, gadgetsRepo, lockedPullRequest)
					return err
				})
			}}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newLockedRig(t, lockedState{headStored: true, delivered: true})
			if err := deliveryOf(behind, r.away)(r.ctx, r, r.pool); err != nil {
				t.Fatalf("seed the pull request behind it: %v", err)
			}
			claimMarkExec(t, r.pool, `insert into pull_request_window_facts (repo, number, head_sha) values ($1, $2, $3) on conflict do nothing`, gadgetsRepo, lockedPullRequest, head)
			write := row.write(t)
			moves := row.moves(r)
			if !crossLockedWrites(t, r, moves, lockedWrite{name: row.name, run: func(ctx context.Context, _ *lockedRig, pool *store.Pool) error { return write(ctx, pool) }}) {
				t.Fatalf("%s ended before %s, so the two did not cross", row.name, moves.name)
			}
			r.requireTheKeysOfTheItem(t, 2)
		})
	}
}
