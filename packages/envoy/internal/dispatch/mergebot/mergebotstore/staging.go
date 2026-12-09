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

var errStagingNotBuilt = errors.New("merge bot staging is not built")

// Every read returns the database clock in the statement that reads its state.
// Pushes and cancellation counts are read in the same snapshot as their parent.
const stagingSelect = `select now(), s.repo, s.id, s.group_id,
 coalesce(s.half_of, '00000000-0000-0000-0000-000000000000'::uuid), s.base_sha, s.members,
 coalesce(s.sha,''), coalesce(s.tree,''), s.commits, s.retried, s.first_failure,
 coalesce(s.verdict,''), s.halves, s.started_at, s.ended_at, s.refs_deleted_at,
 coalesce((select jsonb_agg(jsonb_build_object('N',p.n,'Ref',p.ref,'Reason',p.reason,
 'IntendedAt',p.intended_at,'SentAt',p.sent_at,'Run',coalesce(p.run,0),'Retry',p.retry) order by p.n)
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
	var ended, deleted *time.Time
	s := &r.staging
	err := row.Scan(&r.now, &s.Repo, &s.ID, &s.Group, &s.HalfOf, &s.BaseSHA, &s.Members, &s.SHA, &s.Tree, &s.Commits, &s.Retried, &first, &s.Verdict, &s.Halves, &s.StartedAt, &ended, &deleted, &s.Pushes, &s.Cancels)
	if first != nil {
		s.FirstFailure = *first
	}
	if ended != nil {
		s.EndedAt = *ended
	}
	if deleted != nil {
		s.RefsDeletedAt = *deleted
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
func (s *Store) DayStagings(ctx context.Context, repo string, day time.Time) ([]mergebot.Staging, error) {
	from, to := dayBounds(day)
	rows, err := s.stagings(ctx, `where s.repo=$1 and s.started_at >= $2 and s.started_at < $3 order by s.started_at,s.id`, repo, from, to)
	out := make([]mergebot.Staging, len(rows))
	for i, r := range rows {
		out[i] = r.staging
	}
	return out, err
}
func (s *Store) StartStaging(ctx context.Context, staging mergebot.Staging) (bool, error) {
	if staging.ID.Version() != 7 || len(staging.Members) == 0 {
		return false, errors.New("staging needs a version-7 id and members")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// Serialize starts even when the preceding in-flight row ends between reads.
	if _, err = tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, staging.Repo); err != nil {
		return false, err
	}
	var half any
	if staging.HalfOf != uuid.Nil {
		half = staging.HalfOf
	}
	tag, err := tx.Exec(ctx, `insert into merge_bot_stagings(repo,id,group_id,half_of,base_sha,members,commits)
 select $1,$2,$3,$4,$5,$6,'[]'::jsonb where not exists (
 select 1 from (select base_sha,members from merge_bot_stagings where repo=$1 and ended_at is not null order by ended_at desc,id desc limit 1) e
 where e.base_sha=$5 and (select jsonb_agg(jsonb_build_array(m->'Number',m->'Head') order by ord) from jsonb_array_elements(e.members) with ordinality x(m,ord))=
 (select jsonb_agg(jsonb_build_array(m->'Number',m->'Head') order by ord) from jsonb_array_elements($6::jsonb) with ordinality x(m,ord)))
 on conflict do nothing`, staging.Repo, staging.ID, staging.Group, half, staging.BaseSHA, staging.Members)
	if err != nil {
		return false, err
	}
	if err = tx.Commit(ctx); err != nil {
		return false, err
	}
	return tag.RowsAffected() == 1, nil
}
func (s *Store) InFlightStaging(ctx context.Context, repo string) (mergebot.Staging, time.Time, bool, error) {
	rows, err := s.stagings(ctx, `where s.repo=$1 and s.ended_at is null`, repo)
	if err != nil || len(rows) == 0 {
		return mergebot.Staging{}, time.Time{}, false, err
	}
	return rows[0].staging, rows[0].now, true, nil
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
func (s *Store) EndStaging(ctx context.Context, repo string, id uuid.UUID, expectPush int, expectRun int64, verdict mergebot.StagingVerdict, left []mergebot.StagingLeft, halves [][]int) (bool, error) {
	return s.transition(ctx, repo, id, expectPush, expectRun, func(tx pgx.Tx) (bool, error) {
		if _, err := tx.Exec(ctx, `update merge_bot_stagings set verdict=$3,halves=$4,ended_at=now() where repo=$1 and id=$2`, repo, id, verdict, halves); err != nil {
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
func (s *Store) NextHalf(ctx context.Context, repo string) (mergebot.Staging, []int, bool, error) {
	rows, err := s.stagings(ctx, `where s.repo=$1 and s.verdict='splits' order by s.ended_at,s.id`, repo)
	if err != nil || len(rows) == 0 {
		return mergebot.Staging{}, nil, false, err
	}
	group, found, err := s.LastGroup(ctx, repo)
	if err != nil || !found {
		return mergebot.Staging{}, nil, false, err
	}
	excluded, err := s.ExcludedHeads(ctx, repo)
	if err != nil {
		return mergebot.Staging{}, nil, false, err
	}
	for _, r := range rows {
		for _, half := range r.staging.Halves {
			if !halfCanStage(r.staging, half, group, excluded) {
				continue
			}
			var used bool
			err := s.pool.QueryRow(ctx, `select exists(select 1 from merge_bot_stagings where repo=$1 and half_of=$2 and (select jsonb_agg((m->>'Number')::int order by ord) from jsonb_array_elements(members) with ordinality x(m,ord)) <@ $3::jsonb)`, repo, r.staging.ID, half).Scan(&used)
			if err != nil {
				return mergebot.Staging{}, nil, false, err
			}
			if !used {
				return r.staging, half, true, nil
			}
		}
	}
	return mergebot.Staging{}, nil, false, nil
}

func halfCanStage(split mergebot.Staging, half []int, group mergebot.Group, excluded map[int][]string) bool {
	for _, m := range split.Members {
		if !slices.Contains(half, m.Number) || slices.Contains(excluded[m.Number], m.Head) {
			continue
		}
		current := slices.IndexFunc(group.Members, func(current mergebot.Member) bool { return current.Number == m.Number })
		if current >= 0 {
			if group.Members[current].Head == m.Head {
				return true
			}
			continue
		}
		if slices.ContainsFunc(group.LeftOut, func(l mergebot.LeftOut) bool { return l.Number == m.Number && l.Reason == mergebot.LeftOutBeyondSize }) {
			return true
		}
	}
	return false
}
func (s *Store) LastEndedStaging(ctx context.Context, repo string) (mergebot.Staging, bool, error) {
	rows, err := s.stagings(ctx, `where s.repo=$1 and s.ended_at is not null order by s.ended_at desc,s.id desc limit 1`, repo)
	if err != nil || len(rows) == 0 {
		return mergebot.Staging{}, false, err
	}
	return rows[0].staging, true, nil
}
func (s *Store) ExcludedHeads(ctx context.Context, repo string) (map[int][]string, error) {
	rows, err := s.pool.Query(ctx, `select distinct number,head from merge_bot_staging_left where repo=$1 and reason in ('own_failure','conflict') order by number,head`, repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int][]string{}
	for rows.Next() {
		var number int
		var head string
		if err := rows.Scan(&number, &head); err != nil {
			return nil, err
		}
		out[number] = append(out[number], head)
	}
	return out, rows.Err()
}
func (s *Store) UntoldLeft(ctx context.Context, repo string, limit int) ([]mergebot.StagingLeft, error) {
	rows, err := s.pool.Query(ctx, `select l.repo,l.staging,l.number,l.head,l.issue_key,l.reason,l.run,l.test from merge_bot_staging_left l where l.repo=$1 and not exists(select 1 from merge_bot_tells t where t.repo=l.repo and t.number=l.number and t.head=l.head and t.staging=l.staging) order by l.staging,l.number limit $2`, repo, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.StagingLeft, error) {
		var l mergebot.StagingLeft
		err := row.Scan(&l.Repo, &l.Staging, &l.Number, &l.Head, &l.IssueKey, &l.Reason, &l.Run, &l.Test)
		return l, err
	})
}
func (s *Store) StagingRefsToDelete(ctx context.Context, repo string, keep time.Duration) ([]mergebot.Staging, error) {
	rows, err := s.stagings(ctx, `where s.repo=$1 and s.ended_at < now()-$2::bigint*interval '1 microsecond' and s.refs_deleted_at is null order by s.ended_at,s.id limit 20`, repo, keep.Microseconds())
	out := make([]mergebot.Staging, len(rows))
	for i, r := range rows {
		out[i] = r.staging
	}
	return out, err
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

func (s *Store) NewMergeGroups(ctx context.Context, repo string, limit int) ([]mergebot.MergeGroup, error) {
	return nil, errStagingNotBuilt
}
func (s *Store) StartTreeCheck(ctx context.Context, c mergebot.TreeCheck) (bool, error) {
	return false, errStagingNotBuilt
}
func (s *Store) UnfinishedTreeChecks(ctx context.Context, repo string, limit int) ([]mergebot.TreeCheck, time.Time, error) {
	return nil, time.Time{}, errStagingNotBuilt
}
func (s *Store) AdvanceTreeCheck(ctx context.Context, repo string, id uuid.UUID, from mergebot.TreeCheckState, to mergebot.TreeCheck) (bool, error) {
	return false, errStagingNotBuilt
}
func (s *Store) QueueReadHolding(ctx context.Context, repo, groupSHA string) (mergebot.QueueRead, bool, error) {
	return mergebot.QueueRead{}, false, errStagingNotBuilt
}
