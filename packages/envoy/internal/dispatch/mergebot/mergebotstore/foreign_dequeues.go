package mergebotstore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// JournalledQueueEntries is each entry of numbers' pull requests that an enqueue of a staging still
// in flight holds, which GitHub did not refuse: the entry its answer named, or, while the enqueue
// is unanswered, any entry of the pull request at its head. A staging ends only once none of its
// entries is queued, so its claims end with it. discarded_at does not end them: FailLanding sets it
// before the rollback removes the landing's entries.
func (s *Store) JournalledQueueEntries(ctx context.Context, repo string, numbers []int) ([]mergebot.QueueClaim, error) {
	if len(numbers) == 0 {
		return nil, nil
	}
	wanted := make([]int32, len(numbers))
	for i, n := range numbers {
		wanted[i] = int32(n)
	}
	rows, err := s.pool.Query(ctx, `select e.number, e.head, coalesce(e.response->>'entry',''), (e.response->>'enqueued_at')::timestamptz
		from merge_bot_queue_actions e
		join merge_bot_stagings s on s.repo=e.repo and s.id=e.staging and s.ended_at is null
		where e.repo=$1 and e.action='enqueue' and e.failure='' and e.number=any($2::int[])
		order by e.id`, repo, wanted)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.QueueClaim, error) {
		var claim mergebot.QueueClaim
		var enqueued *time.Time
		err := row.Scan(&claim.Number, &claim.Head, &claim.Entry, &enqueued)
		if enqueued != nil {
			claim.EnqueuedAt = enqueued.UTC()
		}
		return claim, err
	})
}

func (s *Store) IntendForeignDequeue(ctx context.Context, repo string, number int, head, issue string) (int64, error) {
	if repo == "" || number <= 0 || head == "" {
		return 0, errors.New("a queue removal needs a repository, pull request and head")
	}
	var id int64
	err := s.pool.QueryRow(ctx, `insert into merge_bot_foreign_dequeues(repo,number,head,issue_key) values($1,$2,$3,$4)
		on conflict (repo,number,head) where confirmed_at is null and failure='' do update set head=excluded.head
		returning id`, repo, number, head, issue).Scan(&id)
	return id, err
}

func (s *Store) ConfirmForeignDequeue(ctx context.Context, id int64, response string) error {
	_, err := s.pool.Exec(ctx, `update merge_bot_foreign_dequeues set confirmed_at=clock_timestamp(),response=$2::jsonb
		where id=$1 and confirmed_at is null and failure=''`, id, response)
	return err
}

func (s *Store) RefuseForeignDequeue(ctx context.Context, id int64, reason string) error {
	if reason == "" {
		return errors.New("a refused queue removal needs a reason")
	}
	_, err := s.pool.Exec(ctx, `update merge_bot_foreign_dequeues set failure=$2 where id=$1 and confirmed_at is null and failure=''`, id, reason)
	return err
}

func (s *Store) UnsettledForeignDequeues(ctx context.Context, repo string) ([]mergebot.ForeignDequeue, error) {
	return s.foreignDequeues(ctx, `where repo=$1 and confirmed_at is null and failure='' order by id`, repo)
}

func (s *Store) UntoldForeignDequeues(ctx context.Context, repo string, limit int) ([]mergebot.ForeignDequeue, error) {
	return s.foreignDequeues(ctx, `where repo=$1 and confirmed_at is not null and told_at is null order by id limit $2`, repo, limit)
}

func (s *Store) foreignDequeues(ctx context.Context, where string, args ...any) ([]mergebot.ForeignDequeue, error) {
	rows, err := s.pool.Query(ctx, `select id,repo,number,head,issue_key,confirmed_at from merge_bot_foreign_dequeues `+where, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (mergebot.ForeignDequeue, error) {
		var d mergebot.ForeignDequeue
		var confirmed *time.Time
		err := row.Scan(&d.ID, &d.Repo, &d.Number, &d.Head, &d.IssueKey, &confirmed)
		if confirmed != nil {
			d.ConfirmedAt = *confirmed
		}
		return d, err
	})
}

// ClaimForeignDequeueTellTx claims the tell of removal id in its caller's transaction, once: a
// rolled-back comment releases the claim.
func ClaimForeignDequeueTellTx(ctx context.Context, tx pgx.Tx, id int64) (bool, error) {
	tag, err := tx.Exec(ctx, `update merge_bot_foreign_dequeues set told_at=clock_timestamp() where id=$1 and confirmed_at is not null and told_at is null`, id)
	return tag.RowsAffected() == 1, err
}
