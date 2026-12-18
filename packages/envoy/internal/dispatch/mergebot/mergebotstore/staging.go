package mergebotstore

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// stagingPassedAtSQL is when staging s's run passed: tested_at, or ended_at for a passing
// staging that ended before tested_at was recorded. It is null for a staging that never passed.
const stagingPassedAtSQL = `coalesce(s.tested_at,case when s.verdict in ('passed','lands') then s.ended_at end)`

// stagingAuthoritySQL holds while staging s's passing run may still prove what it tested.
// A revoked staging keeps its passing verdict, so its discard alone withdraws that proof.
const stagingAuthoritySQL = `s.verdict in ('passed','lands') and s.discarded_at is null and ` + stagingPassedAtSQL + ` is not null`

// Every read returns the database clock in the statement that reads its state.
// Pushes and cancellation counts are read in the same snapshot as their parent.
const stagingSelect = `select now(), s.repo, s.id, s.group_id,
 coalesce(s.half_of, '00000000-0000-0000-0000-000000000000'::uuid), s.base_sha, s.members,
 coalesce(s.sha,''), coalesce(s.tree,''), s.commits, s.retried, s.first_failure,
 coalesce(s.verdict,''), s.halves, s.started_at, coalesce(s.started_mode,''), s.ended_at, ` + stagingPassedAtSQL + `, s.refs_deleted_at, s.consumed_halves,
 coalesce(s.ahead, '00000000-0000-0000-0000-000000000000'::uuid), s.discarded_at,
 coalesce((select jsonb_agg(jsonb_build_object('N',p.n,'Ref',p.ref,'Reason',p.reason,
 'IntendedAt',p.intended_at,'SentAt',p.sent_at,'CompletedAt',p.completed_at,'Run',coalesce(p.run,0),'Retry',p.retry) order by p.n)
 from merge_bot_staging_pushes p where p.repo=s.repo and p.staging=s.id),'[]'::jsonb),
 coalesce((select jsonb_object_agg(c.work,c.n) from
 (select work,count(*) as n from merge_bot_staging_cancels where repo=s.repo and staging=s.id group by work)c),'{}'::jsonb)
 from merge_bot_stagings s `

type stagingRead struct {
	staging mergebot.Staging
	now     time.Time
}

func scanStaging(row pgx.CollectableRow) (stagingRead, error) {
	var r stagingRead
	var first *mergebot.FailureContext
	var ended, tested, deleted, discarded *time.Time
	var members []memberRow
	s := &r.staging
	err := row.Scan(&r.now, &s.Repo, &s.ID, &s.Group, &s.HalfOf, &s.BaseSHA, &members, &s.SHA, &s.Tree, &s.Commits, &s.Retried, &first, &s.Verdict, &s.Halves, &s.StartedAt, &s.StartedMode, &ended, &tested, &deleted, &s.ConsumedHalves, &s.Ahead, &discarded, &s.Pushes, &s.Cancels)
	s.Members = membersOf(members)
	if first != nil {
		s.FirstFailure = *first
	}
	if ended != nil {
		s.EndedAt = *ended
	}
	if tested != nil {
		s.TestedAt = *tested
	}
	if deleted != nil {
		s.RefsDeletedAt = *deleted
	}
	if discarded != nil {
		s.DiscardedAt = *discarded
	}
	return r, err
}
func (s *Store) stagings(ctx context.Context, where string, args ...any) ([]stagingRead, error) {
	rows, err := s.pool.Query(ctx, stagingSelect+where, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, scanStaging)
}

// oneStaging is the first staging where names, if any.
func (s *Store) oneStaging(ctx context.Context, where string, args ...any) (stagingRead, bool, error) {
	rows, err := s.stagings(ctx, where, args...)
	if err != nil || len(rows) == 0 {
		return stagingRead{}, false, err
	}
	return rows[0], true, nil
}

// stagingList is the stagings where names, without their read times.
func (s *Store) stagingList(ctx context.Context, where string, args ...any) ([]mergebot.Staging, error) {
	rows, err := s.stagings(ctx, where, args...)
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
	return s.stagingList(ctx, `where s.repo=$1 and s.started_at >= $2 and s.started_at < $3 order by s.started_at,s.id`, repo, from, to)
}

// StartStaging starts staging under the repository's chain depth: it refuses while the repository
// already has depth unended stagings. A staging with no Ahead starts on main only while no live
// staging (one not discarded) is unended; a follower names the newest live staging as Ahead and that
// staging's recorded commit as its base.
func (s *Store) StartStaging(ctx context.Context, staging mergebot.Staging, depth int) (bool, error) {
	if staging.ID.Version() != 7 || len(staging.Members) == 0 {
		return false, errors.New("staging needs a version-7 id and members")
	}
	if depth < 1 {
		return false, errors.New("staging needs a chain depth of at least 1")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Serialize starts even when a preceding unended row ends between reads.
	if _, err = tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, staging.Repo); err != nil {
		return false, err
	}
	// An ending unended row may publish a unit hold: observe that ending before checking holds. A
	// discarded follower whose run has not ended keeps its slot, so replacement builds cannot grow
	// an unbounded discarded tail.
	rows, err := tx.Query(ctx, `select id,discarded_at is not null,coalesce(sha,'') from merge_bot_stagings
 where repo=$1 and ended_at is null order by started_at,id for update`, staging.Repo)
	if err != nil {
		return false, err
	}
	type unendedRow struct {
		id        uuid.UUID
		discarded bool
		sha       string
	}
	unended, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (unendedRow, error) {
		var u unendedRow
		err := row.Scan(&u.id, &u.discarded, &u.sha)
		return u, err
	})
	if err != nil || len(unended) >= depth {
		return false, err
	}
	live := slices.DeleteFunc(unended, func(u unendedRow) bool { return u.discarded })
	switch {
	case staging.Ahead == uuid.Nil && len(live) > 0:
		return false, nil
	case staging.Ahead != uuid.Nil && len(live) == 0:
		return false, nil
	case staging.Ahead != uuid.Nil:
		if tail := live[len(live)-1]; tail.id != staging.Ahead || tail.sha == "" || tail.sha != staging.BaseSHA {
			return false, nil
		}
	}
	var half any
	if staging.HalfOf != uuid.Nil {
		half = staging.HalfOf
	}
	holds, err := mergebot.ReadStagingHolds(ctx, holdReader{tx}, staging.Repo, staging.Members)
	if err != nil {
		return false, err
	}
	if len(mergebot.EligibleAfterStagingHolds(staging.Members, staging.BaseSHA, holds)) != len(staging.Members) {
		return false, nil
	}
	members := memberRowsOf(staging.Members)
	tag, err := tx.Exec(ctx, `insert into merge_bot_stagings(repo,id,group_id,half_of,base_sha,members,commits,started_mode,ahead)
 select $1,$2,$3,$4,$5,$6,'[]'::jsonb,nullif($7,''),$8 where not exists (
 select 1 from (select base_sha,members from merge_bot_stagings where repo=$1 and ended_at is not null and verdict in ('passed','lands','leaves','splits','conflict') order by ended_at desc,id desc limit 1) e
 where e.base_sha=$5 and (select jsonb_agg(jsonb_build_array(m->'number',m->'head') order by ord) from jsonb_array_elements(e.members) with ordinality x(m,ord))=
 (select jsonb_agg(jsonb_build_array(m->'number',m->'head') order by ord) from jsonb_array_elements($6::jsonb) with ordinality x(m,ord)))
 on conflict do nothing`, staging.Repo, staging.ID, staging.Group, half, staging.BaseSHA, members, staging.StartedMode, optionalUUID(staging.Ahead))
	if err != nil {
		return false, err
	}
	if tag.RowsAffected() != 1 {
		return false, nil
	}
	if staging.HalfOf != uuid.Nil {
		claimed, err := consumeStartedHalfTx(ctx, tx, staging)
		if err != nil || !claimed {
			return false, err
		}
	}
	if err = tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// InFlightStaging is the repository's oldest unended staging, the head of its chain.
func (s *Store) InFlightStaging(ctx context.Context, repo string) (mergebot.Staging, time.Time, bool, error) {
	r, found, err := s.oneStaging(ctx, `where s.repo=$1 and s.ended_at is null order by s.started_at,s.id limit 1`, repo)
	return r.staging, r.now, found, err
}

// InFlightStagings is every unended staging of the repository, its chain in start order, a
// discarded follower whose run has not ended included, with the database clock of the read.
func (s *Store) InFlightStagings(ctx context.Context, repo string) ([]mergebot.Staging, time.Time, error) {
	rows, err := s.stagings(ctx, `where s.repo=$1 and s.ended_at is null order by s.started_at,s.id`, repo)
	if err != nil || len(rows) == 0 {
		return nil, time.Time{}, err
	}
	chain := make([]mergebot.Staging, len(rows))
	for i, r := range rows {
		chain[i] = r.staging
	}
	return chain, rows[0].now, nil
}

// transition locks the parent before checking the newest push and its run. Every
// staging writer takes this lock, so a stale pod cannot change a later state. A discarded
// staging, or a follower whose group ahead fell (groupAheadFellSQL), takes no write: its late
// results judge, count, push and blame nothing.
func (s *Store) transition(ctx context.Context, repo string, id uuid.UUID, n int, run int64, apply func(pgx.Tx) (bool, error)) (bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var ended *time.Time
	var discarded, aheadFell bool
	err = tx.QueryRow(ctx, `select s.ended_at,s.discarded_at is not null,
 exists(select 1 from merge_bot_stagings a where a.repo=s.repo and a.id=s.ahead and `+groupAheadFellSQL+`)
 from merge_bot_stagings s where s.repo=$1 and s.id=$2 for update of s`, repo, id).Scan(&ended, &discarded, &aheadFell)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if ended != nil || discarded || aheadFell {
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
		var retried []string
		if err := tx.QueryRow(ctx, `select sha,retried from merge_bot_stagings where repo=$1 and id=$2`, repo, id).Scan(&sha, &retried); err != nil {
			return false, err
		}
		if sha == nil {
			return false, nil
		}
		if push.Reason == mergebot.PushRetry {
			if len(push.Retry) == 0 {
				return false, errors.New("retry push has no pairs")
			}
			for _, pair := range push.Retry {
				if slices.Contains(retried, pair.Target) {
					return false, nil
				}
			}
			for _, pair := range push.Retry {
				if !slices.Contains(retried, pair.Target) {
					retried = append(retried, pair.Target)
				}
			}
			if _, err := tx.Exec(ctx, `update merge_bot_stagings set retried=$3 where repo=$1 and id=$2`, repo, id, retried); err != nil {
				return false, err
			}
		}
		if push.Retry == nil {
			push.Retry = []mergebot.RetryPair{}
		}
		tag, err := tx.Exec(ctx, `insert into merge_bot_staging_pushes(repo,staging,n,ref,reason,retry) values($1,$2,$3,$4,$5,$6) on conflict do nothing`, repo, id, push.N, push.Ref, push.Reason, push.Retry)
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
			ended_at=case when $6='land' and $3 in ('passed','lands') then null else now() end,
			tested_at=case when $3 in ('passed','lands') then now() else tested_at end,ended_mode=$6 where repo=$1 and id=$2 and verdict is null`, repo, id, verdict, halves, count, mode)
		if err != nil || tag.RowsAffected() != 1 {
			return false, err
		}
		for _, l := range left {
			if _, err := tx.Exec(ctx, `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test) values($1,$2,$3,$4,$5,$6,$7,$8)`, repo, id, l.Number, l.Head, l.IssueKey, l.Reason, l.Run, l.Test); err != nil {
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
	return s.stagingList(ctx, `where s.repo=$1 and s.ended_at < now()-$2::bigint*interval '1 microsecond' and s.refs_deleted_at is null order by s.ended_at,s.id limit 20`, repo, keep.Microseconds())
}
func (s *Store) RecordStagingRefsDeleted(ctx context.Context, repo string, id uuid.UUID) error {
	_, err := s.pool.Exec(ctx, `update merge_bot_stagings set refs_deleted_at=now() where repo=$1 and id=$2 and ended_at is not null and refs_deleted_at is null`, repo, id)
	return err
}
func (s *Store) ClaimStagingStep(ctx context.Context, repo string, interval time.Duration) (bool, error) {
	tag, err := s.pool.Exec(ctx, `insert into merge_bot_staging_claims(repo,claimed_at) values($1,now()) on conflict(repo) do update set claimed_at=excluded.claimed_at where merge_bot_staging_claims.claimed_at <= excluded.claimed_at-$2::bigint*interval '1 microsecond'`, repo, interval.Microseconds())
	return tag.RowsAffected() == 1, err
}
func (s *Store) RecordFirstFailure(ctx context.Context, repo string, id uuid.UUID, run int64, attempt int, started time.Time) (mergebot.FailureContext, error) {
	var failure mergebot.FailureContext
	if run <= 0 || attempt < 1 || started.IsZero() {
		return failure, errors.New("first failure has no run, attempt or GitHub start")
	}
	_, err := s.transition(ctx, repo, id, -1, 0, func(tx pgx.Tx) (bool, error) {
		err := tx.QueryRow(ctx, `update merge_bot_stagings set first_failure=coalesce(first_failure,$3::jsonb) where repo=$1 and id=$2 returning first_failure`, repo, id, mergebot.FailureContext{Run: run, Attempt: attempt, StartedAt: started}).Scan(&failure)
		return err == nil, err
	})
	return failure, err
}
