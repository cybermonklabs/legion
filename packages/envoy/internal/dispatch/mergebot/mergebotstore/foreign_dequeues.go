package mergebotstore

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// JournalledQueueEntries is the head of each of entries' pull requests the journal wrote, by
// number: an enqueue intent at that head GitHub did not refuse, of a staging still in flight, with
// no confirmed dequeue or observed removal of it after, in the same staging. A staging ends only
// once none of its entries is queued (FinishLanding after every member merged, DiscardStaging after
// its rollback or drain found nothing of it queued), so an entry at the same head after that is
// someone else's, even where the bot could not read who took its own entry out. discarded_at does
// not end that: FailLanding sets it before the rollback removes the landing's entries.
func (s *Store) JournalledQueueEntries(ctx context.Context, repo string, entries []mergebot.QueueEntry) (map[int]string, error) {
	journalled := map[int]string{}
	if len(entries) == 0 {
		return journalled, nil
	}
	numbers, heads := make([]int32, len(entries)), make([]string, len(entries))
	for i, e := range entries {
		numbers[i], heads[i] = int32(e.Number), e.Head
	}
	rows, err := s.pool.Query(ctx, `select distinct e.number, e.head from merge_bot_queue_actions e
		join unnest($2::int[], $3::text[]) q(number, head) on q.number=e.number and q.head=e.head
		join merge_bot_stagings s on s.repo=e.repo and s.id=e.staging and s.ended_at is null
		where e.repo=$1 and e.action='enqueue' and e.failure=''
		and not exists (select 1 from merge_bot_queue_actions d where d.repo=e.repo and d.staging=e.staging
			and d.number=e.number and d.head=e.head and d.action in ('dequeue','removed') and d.confirmed_at is not null)`,
		repo, numbers, heads)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var number int
		var head string
		if err := rows.Scan(&number, &head); err != nil {
			return nil, err
		}
		journalled[number] = head
	}
	return journalled, rows.Err()
}

// IntendForeignDequeue journals the removal of an entry the journal did not write, and answers the
// entry's one unsettled intent: a new one, or one a lost answer left.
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

// ConfirmForeignDequeue records GitHub's answer, or the read that found the entry gone, once.
func (s *Store) ConfirmForeignDequeue(ctx context.Context, id int64, response string) error {
	_, err := s.pool.Exec(ctx, `update merge_bot_foreign_dequeues set confirmed_at=clock_timestamp(),response=$2::jsonb
		where id=$1 and confirmed_at is null and failure=''`, id, response)
	return err
}

// RefuseForeignDequeue records GitHub's refusal of a removal, which settles its intent unconfirmed.
func (s *Store) RefuseForeignDequeue(ctx context.Context, id int64, reason string) error {
	if reason == "" {
		return errors.New("a refused queue removal needs a reason")
	}
	_, err := s.pool.Exec(ctx, `update merge_bot_foreign_dequeues set failure=$2 where id=$1 and confirmed_at is null and failure=''`, id, reason)
	return err
}

// UnsettledForeignDequeues is each removal of repo journalled and neither confirmed nor refused.
func (s *Store) UnsettledForeignDequeues(ctx context.Context, repo string) ([]mergebot.ForeignDequeue, error) {
	return s.foreignDequeues(ctx, `where repo=$1 and confirmed_at is null and failure='' order by id`, repo)
}

// UntoldForeignDequeues is each confirmed removal of repo whose issue is not yet told, oldest
// first, at most limit of them.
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
