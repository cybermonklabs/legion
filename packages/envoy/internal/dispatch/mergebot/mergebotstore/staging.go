package mergebotstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// stagingPassedAtSQL is when staging s's run passed: tested_at, or ended_at for a passing
// staging that ended before tested_at was recorded. It is null for a staging that never passed.
const stagingPassedAtSQL = `coalesce(s.tested_at,case when s.verdict in ('passed','lands') then s.ended_at end)`

// stagingAuthoritySQL holds while staging s's passing run may still prove what it tested.
// A revoked staging keeps its passing verdict, so its discard alone withdraws that proof.
const stagingAuthoritySQL = `s.verdict in ('passed','lands') and s.discarded_at is null and ` + stagingPassedAtSQL + ` is not null`

// Every read returns the database clock in the statement that reads its state.
// Pushes and cancellation counts are read in the same snapshot as their parent.
const stagingSelectPrefix = `select now(), s.repo, s.id, s.group_id,
 coalesce(s.half_of, '00000000-0000-0000-0000-000000000000'::uuid), s.base_sha, s.members,
 coalesce(s.sha,''), coalesce(s.tree,''), s.commits, s.retried,
 coalesce(s.verdict,''), s.halves, s.started_at, coalesce(s.started_mode,''), s.ended_at, coalesce(s.ended_mode,''), ` + stagingPassedAtSQL + `, s.refs_deleted_at, s.consumed_halves,
 coalesce((select jsonb_agg(jsonb_build_object('N',p.n,'Ref',p.ref,'Reason',p.reason,
 'IntendedAt',p.intended_at,'SentAt',p.sent_at,'CompletedAt',p.completed_at,'Run',coalesce(p.run,0),'HasRetry',p.retry <> '[]'::jsonb`
const stagingSelectSuffix = `) order by p.n)
 from merge_bot_staging_pushes p where p.repo=s.repo and p.staging=s.id),'[]'::jsonb),
 coalesce((select jsonb_object_agg(c.work,c.n) from
 (select work,count(*) as n from merge_bot_staging_cancels where repo=s.repo and staging=s.id group by work)c),'{}'::jsonb)
 from merge_bot_stagings s `

const stagingSelect = stagingSelectPrefix + stagingSelectSuffix
const stagingHistorySelect = stagingSelectPrefix + `,'Retry',p.retry,'BaseRuns',coalesce(
 (select c.base_runs from merge_bot_run_causes c where c.repo=p.repo and c.run=p.run and c.attempt=1 and c.group_sha=s.sha),'[]'::jsonb)` + stagingSelectSuffix

type stagingRead struct {
	staging mergebot.Staging
	now     time.Time
}

func scanStaging(row pgx.CollectableRow) (stagingRead, error) {
	var r stagingRead
	var ended, tested, deleted *time.Time
	var members []memberRow
	s := &r.staging
	err := row.Scan(&r.now, &s.Repo, &s.ID, &s.Group, &s.HalfOf, &s.BaseSHA, &members, &s.SHA, &s.Tree, &s.Commits, &s.Retried, &s.Verdict, &s.Halves, &s.StartedAt, &s.StartedMode, &ended, &s.EndedMode, &tested, &deleted, &s.ConsumedHalves, &s.Pushes, &s.Cancels)
	s.Members = membersOf(members)
	if ended != nil {
		s.EndedAt = *ended
	}
	if tested != nil {
		s.TestedAt = *tested
	}
	if deleted != nil {
		s.RefsDeletedAt = *deleted
	}
	return r, err
}
func (s *Store) stagings(ctx context.Context, query string, args ...any) ([]stagingRead, error) {
	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanStaging)
}

// oneStaging is the first staging where names, if any.
func (s *Store) oneStaging(ctx context.Context, where string, args ...any) (stagingRead, bool, error) {
	rows, err := s.stagings(ctx, stagingSelect+where, args...)
	if err != nil || len(rows) == 0 {
		return stagingRead{}, false, err
	}
	return rows[0], true, nil
}

// stagingList collects the query's stagings without their read times.
func (s *Store) stagingList(ctx context.Context, query string, args ...any) ([]mergebot.Staging, error) {
	rows, err := s.stagings(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	out := make([]mergebot.Staging, len(rows))
	for i, r := range rows {
		out[i] = r.staging
	}
	return out, nil
}
func (s *Store) DayStagings(ctx context.Context, repo string, day time.Time) ([]mergebot.Staging, error) {
	from, to := dayBounds(day)
	return s.stagingList(ctx, stagingHistorySelect+`where s.repo=$1 and s.started_at >= $2 and s.started_at < $3 order by s.started_at,s.id`, repo, from, to)
}

func (s *Store) StagingRunsAt(ctx context.Context, repo, sha string) ([]int64, error) {
	rows, err := s.pool.Query(ctx, `select distinct p.run
 from merge_bot_stagings s join merge_bot_staging_pushes p on p.repo=s.repo and p.staging=s.id
 where s.repo=$1 and s.sha=$2 and p.run is not null order by p.run`, repo, sha)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

// StartStaging starts staging. A half's start (HalfOf) consumes its half of the split and records
// drops, each a member the half's selection or a read of its head left out, as departures of the
// split, in the same transaction (consumeStartedHalfTx). Any other start takes no drops.
func (s *Store) StartStaging(ctx context.Context, staging mergebot.Staging, drops []mergebot.StagingDrop) (bool, error) {
	err := inTx(ctx, s.pool.Begin, func(tx pgx.Tx) error { return startStagingTx(ctx, tx, staging, drops) })
	return err == nil, err
}

// TryStartStaging answers with StartStaging's error for staging and drops, and starts nothing.
func (s *Store) TryStartStaging(ctx context.Context, staging mergebot.Staging, drops []mergebot.StagingDrop) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	return startStagingTx(ctx, tx, staging, drops)
}

func startStagingTx(ctx context.Context, tx pgx.Tx, staging mergebot.Staging, drops []mergebot.StagingDrop) error {
	if staging.ID.Version() != 7 || len(staging.Members) == 0 {
		return errors.New("staging needs a version-7 id and members")
	}
	if staging.HalfOf == uuid.Nil && len(drops) > 0 {
		return errors.New("only a half's start records drops of its split")
	}
	// Serialize starts even when the preceding in-flight row ends between reads.
	if err := lockStagingStarts(ctx, tx, staging.Repo); err != nil {
		return err
	}
	var judgedAt time.Time
	if staging.RequireCurrentGroup {
		var judged, current bool
		err := tx.QueryRow(ctx, `select d.judgement > 0 and d.judgement = j.judgement,
			coalesce(nullif(p.pending,''),p.completed) = d.input
			from merge_window_decision_inputs d join merge_window_passes p on p.repo=d.repo
			join merge_bot_judgements j on j.repo=d.repo
			where d.repo=$1 for share of d,p,j`, staging.Repo).Scan(&judged, &current)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if !judged {
			return mergebot.RefusedNotJudged
		}
		if !current {
			return mergebot.RefusedInputAhead
		}
		var latest uuid.UUID
		err = tx.QueryRow(ctx, `select id,pass_at from merge_bot_groups where repo=$1
			order by judgement desc,pass_at desc,id desc limit 1`, staging.Repo).Scan(&latest, &judgedAt)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if latest != staging.Group {
			return mergebot.RefusedNewerGroup
		}
	}
	// An ending active row may publish a unit hold. Observe that ending before
	// checking holds, rather than waiting on the unique index after stale reads.
	var active uuid.UUID
	err := tx.QueryRow(ctx, `select id from merge_bot_stagings where repo=$1 and ended_at is null for update`, staging.Repo).Scan(&active)
	if err == nil {
		return mergebot.RefusedInFlight
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if staging.RequireCurrentGroup {
		doubted, err := delivery.ApprovalsDoubted(ctx, tx, staging.Repo, numbersOf(staging.Members), !staging.ChecksApprove, !staging.ReviewsApprove)
		if err != nil {
			return err
		}
		if doubted {
			return mergebot.RefusedApprovalUnread
		}
	}
	if staging.StoredApprovals {
		judged, err := delivery.StoredApprovalsJudged(ctx, tx, staging.Repo, numbersOf(staging.Members), judgedAt)
		if err != nil {
			return err
		}
		if !judged {
			return mergebot.RefusedApprovalUnjudged
		}
	}
	var half any
	if staging.HalfOf != uuid.Nil {
		half = staging.HalfOf
	}
	holds, err := mergebot.ReadStagingHolds(ctx, holdReader{tx}, staging.Repo, staging.Members)
	if err != nil {
		return err
	}
	if len(mergebot.EligibleAfterStagingHolds(staging.Members, staging.BaseSHA, holds)) != len(staging.Members) {
		return mergebot.RefusedHeld
	}
	members := memberRowsOf(staging.Members)
	// The latest staging that ended on a result stands for the same contents at the same base,
	// except for land, which lands only a staging it started and that ended in land: land tests
	// again what another mode tested, and what passed in drain, which landed nothing.
	tag, err := tx.Exec(ctx, `insert into merge_bot_stagings(repo,id,group_id,half_of,base_sha,members,commits,started_mode)
 select $1,$2,$3,$4,$5,$6,'[]'::jsonb,nullif($7,'') where not exists (
 select 1 from (select base_sha,members,started_mode,ended_mode from merge_bot_stagings where repo=$1 and ended_at is not null and verdict in ('passed','lands','leaves','splits','conflict') order by ended_at desc,id desc limit 1) e
 where e.base_sha=$5 and ($7<>'land' or (e.started_mode='land' and e.ended_mode='land')) and (select jsonb_agg(jsonb_build_array(m->'number',m->'head') order by ord) from jsonb_array_elements(e.members) with ordinality x(m,ord))=
 (select jsonb_agg(jsonb_build_array(m->'number',m->'head') order by ord) from jsonb_array_elements($6::jsonb) with ordinality x(m,ord)))
 on conflict do nothing`, staging.Repo, staging.ID, staging.Group, half, staging.BaseSHA, members, staging.StartedMode)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return mergebot.RefusedTested
	}
	if staging.HalfOf != uuid.Nil {
		claimed, err := consumeStartedHalfTx(ctx, tx, staging, drops)
		if err != nil {
			return err
		}
		if !claimed {
			return mergebot.RefusedHalfWasClosed
		}
	}
	return nil
}

func (s *Store) StoredApprovals(ctx context.Context, repo string, numbers []int) (map[int][]mergewindow.Approval, error) {
	return delivery.StoredApprovals(ctx, s.pool, repo, numbers)
}

// DoubtApprovals leaves the approval check alone: a start asks about reviews only where they approve.
func (s *Store) DoubtApprovals(ctx context.Context, repo string, numbers []int) error {
	return inTx(ctx, s.pool.Begin, func(tx pgx.Tx) error {
		return delivery.DoubtApprovals(ctx, tx, repo, numbers, mergewindow.ApprovalCheck{}, "")
	})
}

func (s *Store) InFlightStaging(ctx context.Context, repo string) (mergebot.Staging, time.Time, bool, error) {
	r, found, err := s.oneStaging(ctx, `where s.repo=$1 and s.ended_at is null`, repo)
	return r.staging, r.now, found, err
}

// transition locks the parent before checking the newest push and its run. Every
// staging writer takes this lock, so a stale pod cannot change a later state.
func (s *Store) transition(ctx context.Context, repo string, id uuid.UUID, n int, run int64, apply func(pgx.Tx) (bool, error)) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var ended *time.Time
	err = tx.QueryRow(ctx, `select ended_at from merge_bot_stagings where repo=$1 and id=$2 for update`, repo, id).Scan(&ended)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if ended != nil {
		return false, nil
	}
	if n >= 0 {
		var newest int
		var current int64
		err = tx.QueryRow(ctx, `select coalesce(max(n),0),coalesce((select run from merge_bot_staging_pushes where repo=$1 and staging=$2 order by n desc limit 1),0) from merge_bot_staging_pushes where repo=$1 and staging=$2`, repo, id).Scan(&newest, &current)
		if err != nil {
			return false, err
		}
		if newest != n || current != run {
			return false, nil
		}
	}
	ok, err := apply(tx)
	if err != nil || !ok {
		return ok, err
	}
	if err = tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}
func (s *Store) RecordStagingBuild(ctx context.Context, repo string, id uuid.UUID, sha, tree string, commits []string) (bool, error) {
	if sha == "" || tree == "" || len(commits) == 0 {
		return false, errors.New("empty staging build")
	}
	return s.transition(ctx, repo, id, 0, 0, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `update merge_bot_stagings set sha=$3,tree=$4,commits=$5 where repo=$1 and id=$2 and sha is null`, repo, id, sha, tree, commits)
		return tag.RowsAffected() == 1, err
	})
}
func (s *Store) IntendPush(ctx context.Context, repo string, id uuid.UUID, after int, expectRun int64, push mergebot.StagingPush) (bool, error) {
	return s.transition(ctx, repo, id, after, expectRun, func(tx pgx.Tx) (bool, error) {
		if push.N != after+1 || push.Ref != fmt.Sprintf("automation/merge-bot/%s/%d", id, push.N) {
			return false, errors.New("staging push has another number or ref")
		}
		var sha *string
		if err := tx.QueryRow(ctx, `select sha from merge_bot_stagings where repo=$1 and id=$2`, repo, id).Scan(&sha); err != nil {
			return false, err
		}
		if sha == nil {
			return false, nil
		}
		if push.Reason == mergebot.PushRetry || push.HasRetry {
			return false, errors.New("the merge bot does not start keyed retries")
		}
		tag, err := tx.Exec(ctx, `insert into merge_bot_staging_pushes(repo,staging,n,ref,reason) values($1,$2,$3,$4,$5) on conflict do nothing`, repo, id, push.N, push.Ref, push.Reason)
		return tag.RowsAffected() == 1, err
	})
}
func (s *Store) MarkPushSent(ctx context.Context, repo string, id uuid.UUID, n int) (bool, error) {
	return s.transition(ctx, repo, id, -1, 0, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `update merge_bot_staging_pushes set sent_at=now() where repo=$1 and staging=$2 and n=$3 and sent_at is null and n=(select max(n) from merge_bot_staging_pushes where repo=$1 and staging=$2)`, repo, id, n)
		return tag.RowsAffected() == 1, err
	})
}
func (s *Store) RecordStagingRun(ctx context.Context, repo string, id uuid.UUID, n int, run int64) (bool, error) {
	if run <= 0 {
		return false, errors.New("staging run has no identity")
	}
	return s.transition(ctx, repo, id, n, 0, func(tx pgx.Tx) (bool, error) {
		tag, err := tx.Exec(ctx, `update merge_bot_staging_pushes set run=$4 where repo=$1 and staging=$2 and n=$3 and run is null and sent_at is not null`, repo, id, n, run)
		return tag.RowsAffected() == 1, err
	})
}
func (s *Store) ObserveCancels(ctx context.Context, repo string, id uuid.UUID, n int, run int64, works []string) (map[string]int, bool, error) {
	var counts map[string]int
	ok, err := s.transition(ctx, repo, id, n, run, func(tx pgx.Tx) (bool, error) {
		if _, err := tx.Exec(ctx, `insert into merge_bot_staging_cancels(repo,staging,n,run,work) select $1,$2,$3,$4,work from unnest($5::text[]) work on conflict do nothing`, repo, id, n, run, works); err != nil {
			return false, err
		}
		rows, err := tx.Query(ctx, `select work,count(*) from merge_bot_staging_cancels where repo=$1 and staging=$2 group by work`, repo, id)
		if err != nil {
			return false, err
		}
		defer rows.Close()
		counts = map[string]int{}
		for rows.Next() {
			var work string
			var count int
			if err := rows.Scan(&work, &count); err != nil {
				return false, err
			}
			counts[work] = count
		}
		return true, rows.Err()
	})
	return counts, ok, err
}

// EndStaging ends staging id with verdict, its departures and its halves, in mode. A passing
// verdict keeps the staging in flight to land only when it ends in land and land started it: a
// staging another mode started was built at that mode's group size, so it ends with no landing,
// and its members are staged again.
func (s *Store) EndStaging(ctx context.Context, repo string, id uuid.UUID, expectPush int, expectRun int64, verdict mergebot.StagingVerdict, left []mergebot.StagingLeft, halves [][]int, mode string) (bool, error) {
	return s.transition(ctx, repo, id, expectPush, expectRun, func(tx pgx.Tx) (bool, error) {
		count := 0
		if verdict == mergebot.StagingCancelledThrice {
			var err error
			count, err = nextStagingCooldownCount(ctx, tx, repo, id)
			if err != nil {
				return false, err
			}
		}
		tag, err := tx.Exec(ctx, `update merge_bot_stagings set verdict=$3,halves=$4,hold_count=0,cooldown_count=$5,
			ended_at=case when $6='land' and started_mode='land' and $3 in ('passed','lands') then null else now() end,
			tested_at=case when $3 in ('passed','lands') then now() else tested_at end,ended_mode=$6 where repo=$1 and id=$2 and verdict is null`, repo, id, verdict, halves, count, mode)
		if err != nil || tag.RowsAffected() != 1 {
			return false, err
		}
		for _, l := range left {
			if _, err := tx.Exec(ctx, `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test,log) values($1,$2,$3,$4,$5,$6,$7,$8,$9)`, repo, id, l.Number, l.Head, l.IssueKey, l.Reason, l.Run, l.Test, l.Log); err != nil {
				return false, err
			}
		}
		return true, nil
	})
}

func (s *Store) Staging(ctx context.Context, repo string, id uuid.UUID) (mergebot.Staging, bool, error) {
	r, found, err := s.oneStaging(ctx, `where s.repo=$1 and s.id=$2`, repo, id)
	return r.staging, found, err
}
func (s *Store) StagingRefsToDelete(ctx context.Context, repo string, keep time.Duration) ([]mergebot.Staging, error) {
	return s.stagingList(ctx, stagingSelect+`where s.repo=$1 and s.ended_at < now()-$2::bigint*interval '1 microsecond' and s.refs_deleted_at is null order by s.ended_at,s.id limit 20`, repo, keep.Microseconds())
}
func (s *Store) RecordStagingRefsDeleted(ctx context.Context, repo string, id uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `update merge_bot_stagings set refs_deleted_at=now() where repo=$1 and id=$2 and ended_at is not null and refs_deleted_at is null`, repo, id)
	return err
}
func (s *Store) ClaimStagingStep(ctx context.Context, repo string, interval time.Duration) (bool, error) {
	tag, err := s.pool.Exec(ctx, `insert into merge_bot_staging_claims(repo,claimed_at) values($1,now()) on conflict(repo) do update set claimed_at=excluded.claimed_at where merge_bot_staging_claims.claimed_at <= excluded.claimed_at-$2::bigint*interval '1 microsecond'`, repo, interval.Microseconds())
	return tag.RowsAffected() == 1, err
}

func lockStagingStarts(ctx context.Context, tx pgx.Tx, repo string) error {
	return store.ExecLockWait(ctx, tx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, repo)
}
