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
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// StagingKey is the lock of repo's stagings, held before every transaction of this build that
// writes a row of merge_bot_stagings as a staging moves (StartStaging, transition,
// RetireStagingHalf, ConsumeStagingHalf, RecordStagingRefsDeleted and the teller's notice trigger,
// api.MergeBotTeller.Tell). Each of them also waits for the rows it writes before BEGIN, since a
// writer of an earlier build takes them without the key, so none waits inside its transaction for
// another's row. NewMergeGroups marks ended rows without the key, and waits for none: it takes only
// rows no other transaction holds (skip locked). The key keeps the value StartStaging took inside
// its transaction before it was held, hashtextextended(repo, 0), so a start of a build that takes it
// there and every writer of this one exclude each other.
func StagingKey(repo string) store.AdvisoryKey {
	return store.AdvisoryKey{
		What:    "the merge bot stagings of " + repo,
		Session: `select pg_advisory_lock(hashtextextended($1,0))`,
		Xact:    `select pg_advisory_xact_lock(hashtextextended($1,0))`,
		Unlock:  `select pg_advisory_unlock(hashtextextended($1,0))`,
		Args:    []any{repo},
	}
}

// A writer of a build before StagingKey takes a stagings row without the key: each transaction
// waits for its rows on the held connection before BEGIN (store.HoldStep.AwaitingRows) and takes
// them NOWAIT as it begins. stagingRowWait and stagingRowTake are one staging's row, inFlightWait
// and inFlightTake the repository's in-flight row, if any, and leftRowWait and leftRowTake one
// member's departure from a staging, if recorded.
const (
	stagingRowWait = `select 1 from merge_bot_stagings where repo=$1 and id=$2 for update`
	stagingRowTake = stagingRowWait + ` nowait`
	inFlightWait   = `select 1 from merge_bot_stagings where repo=$1 and ended_at is null for update`
	inFlightTake   = inFlightWait + ` nowait`
	leftRowWait    = `select 1 from merge_bot_staging_left where repo=$1 and staging=$2 and number=$3 for update`
	leftRowTake    = leftRowWait + ` nowait`
)

// stagingRowHold is StagingKey(repo) with staging id's row.
func stagingRowHold(repo string, id uuid.UUID) store.HoldStep {
	return store.HoldKeys(StagingKey(repo)).AwaitingRows(stagingRowWait, stagingRowTake, repo, id)
}

// TellHold is what a tell of left holds from before its transaction begins (api.MergeBotTeller.Tell):
// the repository's staging key, then the departure's row and the staging's, which the notice trigger
// of the tell's insert marks told (merge_bot_mark_notice_told).
func TellHold(left mergebot.StagingLeft) store.HoldStep {
	return store.HoldKeys(StagingKey(left.Repo)).
		AwaitingRows(leftRowWait, leftRowTake, left.Repo, left.Staging, left.Number).
		AwaitingRows(stagingRowWait, stagingRowTake, left.Repo, left.Staging)
}

// runStaging runs apply in a transaction that holds hold from its start (store.Pool.RunHolding),
// and commits it where apply answers true; where apply answers false, whatever it wrote rolls back.
func (s *Store) runStaging(ctx context.Context, hold store.HoldStep, apply func(pgx.Tx) (bool, error)) (bool, error) {
	var ok bool
	err := s.pool.RunHolding(ctx, pgx.TxOptions{}, []store.HoldStep{hold}, func(tx pgx.Tx) error {
		var err error
		ok, err = apply(tx)
		if err != nil || ok {
			return err
		}
		return tx.Rollback(ctx)
	})
	return ok && err == nil, err
}

// Every read returns the database clock in the statement that reads its state.
// Pushes and cancellation counts are read in the same snapshot as their parent.
const stagingSelect = `select now(), s.repo, s.id, s.group_id,
 coalesce(s.half_of, '00000000-0000-0000-0000-000000000000'::uuid), s.base_sha, s.members,
 coalesce(s.sha,''), coalesce(s.tree,''), s.commits, s.retried, s.first_failure,
 coalesce(s.verdict,''), s.halves, s.started_at, s.ended_at, s.refs_deleted_at, s.consumed_halves,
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
	var ended, deleted *time.Time
	var members []memberRow
	s := &r.staging
	err := row.Scan(&r.now, &s.Repo, &s.ID, &s.Group, &s.HalfOf, &s.BaseSHA, &members, &s.SHA, &s.Tree, &s.Commits, &s.Retried, &first, &s.Verdict, &s.Halves, &s.StartedAt, &ended, &deleted, &s.ConsumedHalves, &s.Pushes, &s.Cancels)
	s.Members = membersOf(members)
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

// StartStaging starts staging where the repository has no staging in flight, and where it is a
// half, consumes that half of its split parent in the same transaction. Starts of one repository
// are admitted in turn by its staging key, so the one in-flight row and the parent are only taken
// from a transaction that holds it, and an earlier build's writer of either is waited for before
// BEGIN.
func (s *Store) StartStaging(ctx context.Context, staging mergebot.Staging) (bool, error) {
	if staging.ID.Version() != 7 || len(staging.Members) == 0 {
		return false, errors.New("staging needs a version-7 id and members")
	}
	hold := store.HoldKeys(StagingKey(staging.Repo)).AwaitingRows(inFlightWait, inFlightTake, staging.Repo)
	if staging.HalfOf != uuid.Nil {
		hold = hold.AwaitingRows(stagingRowWait, stagingRowTake, staging.Repo, staging.HalfOf)
	}
	return s.runStaging(ctx, hold, func(tx pgx.Tx) (bool, error) {
		// An ending active row may publish a unit hold. Observe that ending before
		// checking holds, rather than waiting on the unique index after stale reads.
		var active uuid.UUID
		err := tx.QueryRow(ctx, `select id from merge_bot_stagings where repo=$1 and ended_at is null`, staging.Repo).Scan(&active)
		if err == nil {
			return false, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return false, err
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
		tag, err := tx.Exec(ctx, `insert into merge_bot_stagings(repo,id,group_id,half_of,base_sha,members,commits)
 select $1,$2,$3,$4,$5,$6,'[]'::jsonb where not exists (
 select 1 from (select base_sha,members from merge_bot_stagings where repo=$1 and ended_at is not null and verdict in ('passed','lands','leaves','splits','conflict') order by ended_at desc,id desc limit 1) e
 where e.base_sha=$5 and (select jsonb_agg(jsonb_build_array(m->'number',m->'head') order by ord) from jsonb_array_elements(e.members) with ordinality x(m,ord))=
 (select jsonb_agg(jsonb_build_array(m->'number',m->'head') order by ord) from jsonb_array_elements($6::jsonb) with ordinality x(m,ord)))
 on conflict do nothing`, staging.Repo, staging.ID, staging.Group, half, staging.BaseSHA, members)
		if err != nil || tag.RowsAffected() != 1 {
			return false, err
		}
		if staging.HalfOf != uuid.Nil {
			return consumeStartedHalfTx(ctx, tx, staging)
		}
		return true, nil
	})
}
func (s *Store) InFlightStaging(ctx context.Context, repo string) (mergebot.Staging, time.Time, bool, error) {
	r, found, err := s.oneStaging(ctx, `where s.repo=$1 and s.ended_at is null`, repo)
	return r.staging, r.now, found, err
}

// transition holds the staging's row before checking the newest push and its run. Every staging
// writer holds the repository's staging key and this row from its transaction's start
// (stagingRowHold), so a stale pod cannot change a later state, and none waits for the row inside.
func (s *Store) transition(ctx context.Context, repo string, id uuid.UUID, n int, run int64, apply func(pgx.Tx) (bool, error)) (bool, error) {
	return s.runStaging(ctx, stagingRowHold(repo, id), func(tx pgx.Tx) (bool, error) {
		var ended *time.Time
		err := tx.QueryRow(ctx, `select ended_at from merge_bot_stagings where repo=$1 and id=$2`, repo, id).Scan(&ended)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		if err != nil || ended != nil {
			return false, err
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
		return apply(tx)
	})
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

// ClaimStagingDispatch persists the send time and one UUIDv7 intent before the request. A
// definite refusal releases the send time but leaves the intent for the next claim.
func (s *Store) ClaimStagingDispatch(ctx context.Context, repo string, id uuid.UUID, n int, proposed uuid.UUID) (bool, time.Time, uuid.UUID, error) {
	if proposed.Version() != 7 {
		return false, time.Time{}, uuid.Nil, errors.New("dispatch intent must be UUIDv7")
	}
	var started time.Time
	var intent uuid.UUID
	claimed, err := s.transition(ctx, repo, id, n, 0, func(tx pgx.Tx) (bool, error) {
		err := tx.QueryRow(ctx, `update merge_bot_staging_pushes set dispatch_started_at=now(),dispatch_intent=coalesce(dispatch_intent,$4)
 where repo=$1 and staging=$2 and n=$3 and sent_at is not null and dispatch_started_at is null returning dispatch_started_at,dispatch_intent`, repo, id, n, proposed).Scan(&started, &intent)
		if errors.Is(err, pgx.ErrNoRows) {
			err = tx.QueryRow(ctx, `select dispatch_started_at,dispatch_intent from merge_bot_staging_pushes
 where repo=$1 and staging=$2 and n=$3 and dispatch_started_at is not null`, repo, id, n).Scan(&started, &intent)
			if errors.Is(err, pgx.ErrNoRows) {
				return false, nil
			}
			return false, err
		}
		return err == nil, err
	})
	return claimed, started, intent, err
}

// RefuseStagingDispatch releases push n's dispatch claim after GitHub definitely refused the
// dispatch, so no run exists, and counts the refusal with its text. It answers the refusals the
// push now has, or 0 when the claim was no longer held.
func (s *Store) RefuseStagingDispatch(ctx context.Context, repo string, id uuid.UUID, n int, refusal string) (int, error) {
	var refusals int
	_, err := s.transition(ctx, repo, id, n, 0, func(tx pgx.Tx) (bool, error) {
		err := tx.QueryRow(ctx, `update merge_bot_staging_pushes set dispatch_started_at=null,dispatch_refusals=dispatch_refusals+1,dispatch_refusal=$4
 where repo=$1 and staging=$2 and n=$3 and dispatch_started_at is not null and run is null returning dispatch_refusals`, repo, id, n, refusal).Scan(&refusals)
		if errors.Is(err, pgx.ErrNoRows) {
			return false, nil
		}
		return err == nil, err
	})
	return refusals, err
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
		if _, err := tx.Exec(ctx, `update merge_bot_stagings set verdict=$3,halves=$4,hold_count=0,cooldown_count=$5,ended_at=now(),ended_mode=$6 where repo=$1 and id=$2`, repo, id, verdict, halves, count, mode); err != nil {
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

// RecordStagingRefsDeleted stamps an ended staging's refs deleted, holding its row from its
// transaction's start (stagingRowHold).
func (s *Store) RecordStagingRefsDeleted(ctx context.Context, repo string, id uuid.UUID) error {
	_, err := s.runStaging(ctx, stagingRowHold(repo, id), func(tx pgx.Tx) (bool, error) {
		_, err := tx.Exec(ctx, `update merge_bot_stagings set refs_deleted_at=now() where repo=$1 and id=$2 and ended_at is not null and refs_deleted_at is null`, repo, id)
		return err == nil, err
	})
	return err
}

// ClaimStagingStep inserts or renews the repository's staging claim. Every pod's bot claims the
// same row, so a claim holds the repository's staging claim key before its transaction, and the
// statement waits for no claim of an earlier build, which takes the row alone (store.TryWrite).
func (s *Store) ClaimStagingStep(ctx context.Context, repo string, interval time.Duration) (bool, error) {
	var claimed bool
	err := s.pool.RunHolding(ctx, pgx.TxOptions{}, []store.HoldStep{store.HoldKeys(stagingClaimKey(repo))}, func(tx pgx.Tx) error {
		tag, err := store.TryWrite(ctx, tx, `insert into merge_bot_staging_claims(repo,claimed_at) values($1,now()) on conflict(repo) do update set claimed_at=excluded.claimed_at where merge_bot_staging_claims.claimed_at <= excluded.claimed_at-$2::bigint*interval '1 microsecond'`, repo, interval.Microseconds())
		claimed = tag.RowsAffected() == 1
		return err
	})
	return claimed && err == nil, err
}

// stagingClaimKey admits the writes of one repository's merge_bot_staging_claims row: its staging
// claim (ClaimStagingStep) and its half cursor (saveHalfCursor).
func stagingClaimKey(repo string) store.AdvisoryKey {
	return store.AdvisoryKey{
		What:    "the merge bot staging claim of " + repo,
		Session: `select pg_advisory_lock(hashtext('merge_bot_staging_claims:' || $1))`,
		Xact:    `select pg_advisory_xact_lock(hashtext('merge_bot_staging_claims:' || $1))`,
		Unlock:  `select pg_advisory_unlock(hashtext('merge_bot_staging_claims:' || $1))`,
		Args:    []any{repo},
	}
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
