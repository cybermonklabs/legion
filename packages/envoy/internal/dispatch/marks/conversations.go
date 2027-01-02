package marks

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ReadConversationsSQL moves the time up to which the person $1 read each conversation with an agent, writes which older
// replies stay unread, and answers the first post and the agent of each that changed. The time moves only forward. reads is a
// select of root_id, session_id, at and passed_unread_replies, such as inboxsql.ConversationReads gives.
func ReadConversationsSQL(reads string) string {
	return `
	insert into user_threads as held (login, thread_id, kind, agent_session_id, read_through, passed_unread_replies)
	select $1, reads.root_id, 'comment', reads.session_id, reads.at, reads.passed_unread_replies
	from (` + reads + `) reads
	order by reads.root_id
	on conflict (login, thread_id) do update set
	  read_through = greatest(held.read_through, excluded.read_through), passed_unread_replies = excluded.passed_unread_replies
	  where held.read_through < excluded.read_through or held.passed_unread_replies is distinct from excluded.passed_unread_replies
	returning thread_id::text, agent_session_id`
}

// DismissConversations dismisses the conversations that the posts roots begin, up to through or up to now, and answers the
// first post of each. Every element of uncovered is a reply that the caller may not read, and the element of uncoveredRoots at
// the same place is its conversation's first post. The dismissal leaves that reply out, and every other one is read. What a
// dismissal before covers stays covered, and a later one keeps its time.
func DismissConversations(
	ctx context.Context, tx pgx.Tx, login string, through *string, roots, uncoveredRoots, uncovered []string,
) ([]string, error) {
	rows, err := tx.Query(ctx, `
		insert into user_threads as held (login, thread_id, kind, agent_session_id, read_through, dismissed_at, uncovered)
		select $1, root.id, 'comment', root.direct_session_id, root.created_at, least($2::text::timestamptz, now()), missed.replies
		from comments root
		left join (
			select root, array_agg(reply) as replies from unnest($4::uuid[], $5::uuid[]) as named(root, reply) group by root
		) missed on missed.root = root.id
		where root.id = any($3::uuid[]) and root.direct_session_id is not null
		order by root.id
		on conflict (login, thread_id) do update set
		  dismissed_at = greatest(held.dismissed_at, excluded.dismissed_at),
		  uncovered = case when held.dismissed_at is null then excluded.uncovered
		    else nullif(array(select unnest(held.uncovered) intersect select unnest(excluded.uncovered)), '{}') end,
		  passed_unread_replies = nullif(array(select unnest(held.passed_unread_replies) intersect select unnest(excluded.uncovered)), '{}')
		returning thread_id::text
	`, login, through, roots, uncoveredRoots, uncovered)
	if err != nil {
		return nil, fmt.Errorf("dismiss conversations with agents: %w", err)
	}
	dismissed, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("dismiss conversations with agents: %w", err)
	}
	return dismissed, nil
}

// RestoreConversations ends the dismissal of each conversation that one of the posts roots begins, and answers their first
// posts. A dismissal that is later than through stays. Without through, each one ends.
func RestoreConversations(ctx context.Context, tx pgx.Tx, login string, through *string, roots []string) ([]string, error) {
	rows, err := tx.Query(ctx, `
		update user_threads set dismissed_at = null, uncovered = null
		where login = $1 and thread_id = any($3::uuid[]) and agent_session_id is not null
		  and dismissed_at <= coalesce($2::text::timestamptz, 'infinity')
		returning thread_id::text
	`, login, through, roots)
	if err != nil {
		return nil, fmt.Errorf("restore conversations with agents: %w", err)
	}
	restored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("restore conversations with agents: %w", err)
	}
	return restored, nil
}
