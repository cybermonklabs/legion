package mergebotstore

import (
	"context"
	"errors"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// groupAheadFellSQL holds while group ahead a can no longer merge as its follower tested it: it was
// discarded, it ended with a verdict other than passed or lands, or it passed and ended without
// landing (stage and drain end a passed staging at once, unmerged). A group ahead that is running,
// landing or landed stands.
const groupAheadFellSQL = `(a.discarded_at is not null or (a.verdict is not null and a.verdict not in ('passed','lands'))
 or (a.ended_at is not null and a.ended_mode is distinct from 'land'))`

// DiscardFollowers discards each unended follower whose group ahead fell (groupAheadFellSQL). It
// repeats until no follower changes, so a discard reaches the whole dependent suffix, and answers
// how many it discarded. The discard revokes the follower's tested-tree authority, names the group
// ahead and its run, and tells each member so. A follower whose run may still be going keeps its
// chain slot, unended, until EndDiscardedStaging; one with no push sent, a judged result or a
// completed run ends at once.
func (s *Store) DiscardFollowers(ctx context.Context, repo string) (int, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return 0, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	// StartStaging reads the chain's live tail under this lock.
	if _, err = tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1,0))`, repo); err != nil {
		return 0, err
	}
	discarded := 0
	for {
		rows, err := tx.Query(ctx, `select f.id,'the group ahead, staging '||a.id||', '||
 case when a.discarded_at is not null then 'was discarded' when a.verdict in ('passed','lands') then 'passed and ended in '||a.ended_mode||' mode without landing' else 'ended '||a.verdict end||
 coalesce(' after run '||(select p.run from merge_bot_staging_pushes p where p.repo=a.repo and p.staging=a.id and p.run is not null order by p.n desc limit 1),'')
 from merge_bot_stagings f join merge_bot_stagings a on a.repo=f.repo and a.id=f.ahead
 where f.repo=$1 and f.ended_at is null and f.discarded_at is null and `+groupAheadFellSQL+`
 order by f.started_at,f.id for update of f`, repo)
		if err != nil {
			return 0, err
		}
		type follower struct {
			id     uuid.UUID
			reason string
		}
		followers, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (follower, error) {
			var f follower
			err := row.Scan(&f.id, &f.reason)
			return f, err
		})
		if err != nil {
			return 0, err
		}
		if len(followers) == 0 {
			break
		}
		for _, f := range followers {
			if err := discardFollowerTx(ctx, tx, repo, f.id, f.reason); err != nil {
				return 0, err
			}
			discarded++
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return discarded, nil
}

// DiscardFollower discards follower id for reason, as DiscardFollowers discards one, and answers
// whether it changed it: an ended, discarded or unchained staging is left as it is. Its own
// followers are discarded by the next DiscardFollowers.
func (s *Store) DiscardFollower(ctx context.Context, repo string, id uuid.UUID, reason string) (bool, error) {
	if repo == "" || id == uuid.Nil || reason == "" {
		return false, errors.New("discarding a follower needs a repository, staging and reason")
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var follower bool
	err = tx.QueryRow(ctx, `select ended_at is null and discarded_at is null and ahead is not null from merge_bot_stagings where repo=$1 and id=$2 for update`, repo, id).Scan(&follower)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !follower {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if err := discardFollowerTx(ctx, tx, repo, id, reason); err != nil {
		return false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, err
	}
	return true, nil
}

// discardFollowerTx revokes follower id's tested-tree authority, records for each member a
// departure with the reason discarded, the group ahead's latest run and reason, which blames no
// member and only tells it, and ends the follower unless its run may still be going: a follower
// with no push sent, a judged result or a completed run ends at once. It is called with the row
// locked for update.
func discardFollowerTx(ctx context.Context, tx pgx.Tx, repo string, id uuid.UUID, reason string) error {
	if err := revokeStagingTx(ctx, tx, repo, id, reason); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `insert into merge_bot_staging_left(repo,staging,number,head,issue_key,reason,run,test)
 select s.repo,s.id,(m->>'number')::int,m->>'head',coalesce(m->'rank'->>'issue_key',''),$3,
 coalesce((select p.run from merge_bot_staging_pushes p where p.repo=s.repo and p.staging=s.ahead and p.run is not null order by p.n desc limit 1),0),$4
 from merge_bot_stagings s cross join lateral jsonb_array_elements(s.members) m
 where s.repo=$1 and s.id=$2 on conflict do nothing`, repo, id, mergebot.LeftDiscarded, reason); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `update merge_bot_stagings s set ended_at=clock_timestamp(),verdict=$3
 where s.repo=$1 and s.id=$2 and (s.verdict is not null or not exists(
 select 1 from merge_bot_staging_pushes p where p.repo=s.repo and p.staging=s.id and p.sent_at is not null and p.completed_at is null
 and p.n=(select max(n) from merge_bot_staging_pushes where repo=s.repo and staging=s.id)))`, repo, id, mergebot.StagingDiscarded)
	return err
}

// EndDiscardedStaging ends a discarded follower once its run ended, with the verdict discarded,
// which blames no member, holds none and cools none down.
func (s *Store) EndDiscardedStaging(ctx context.Context, repo string, id uuid.UUID) (bool, error) {
	if repo == "" || id == uuid.Nil {
		return false, errors.New("ending a discarded staging needs a repository and staging")
	}
	tag, err := s.pool.Exec(ctx, `update merge_bot_stagings set ended_at=clock_timestamp(),verdict=$3
 where repo=$1 and id=$2 and ended_at is null and discarded_at is not null and verdict is null`, repo, id, mergebot.StagingDiscarded)
	return tag.RowsAffected() == 1, err
}
