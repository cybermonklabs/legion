package marks

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ReadConversationsSQL moves the time up to which the person $1 read each conversation with an agent, and answers the first
// post and the agent of each that moved. The time moves only forward. reads is a select of root_id, session_id and at, such as
// inboxsql.ConversationReads gives.
func ReadConversationsSQL(reads string) string {
	return `
	insert into user_threads as held (login, thread_id, kind, agent_session_id, read_through)
	select $1, reads.root_id, 'comment', reads.session_id, reads.at
	from (` + reads + `) reads
	order by reads.root_id
	on conflict (login, thread_id) do update set read_through = excluded.read_through
	  where held.read_through < excluded.read_through
	returning thread_id::text, agent_session_id`
}

// DismissedConversation is a conversation with an agent that a write dismissed.
type DismissedConversation struct {
	Root string
	// Newly is true where the conversation was not dismissed before.
	Newly bool
}

// DismissConversations dismisses the conversations that the posts roots begin, up to through or up to now, and answers each
// one that it changed. A later dismissal stays.
func DismissConversations(ctx context.Context, tx pgx.Tx, login string, through *string, roots []string) ([]DismissedConversation, error) {
	rows, err := tx.Query(ctx, `
		with prior as materialized (
			select thread_id, dismissed_at from user_threads where login = $1 and thread_id = any($3::uuid[])
		), written as (
			insert into user_threads as held (login, thread_id, kind, agent_session_id, read_through, dismissed_at)
			select $1, root.id, 'comment', root.direct_session_id, root.created_at, least($2::text::timestamptz, now())
			from comments root
			where root.id = any($3::uuid[]) and root.direct_session_id is not null
			order by root.id
			on conflict (login, thread_id) do update set dismissed_at = excluded.dismissed_at
			  where held.dismissed_at is null or held.dismissed_at < excluded.dismissed_at
			returning thread_id
		)
		select written.thread_id::text, prior.dismissed_at is null from written left join prior using (thread_id)
		order by written.thread_id
	`, login, through, roots)
	if err != nil {
		return nil, fmt.Errorf("dismiss conversations with agents: %w", err)
	}
	dismissed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[DismissedConversation])
	if err != nil {
		return nil, fmt.Errorf("dismiss conversations with agents: %w", err)
	}
	return dismissed, nil
}

// RestoreConversations ends the dismissal of each conversation that one of the posts roots begins, and answers their first
// posts. A dismissal that is later than through stays. Without through, each one ends.
func RestoreConversations(ctx context.Context, tx pgx.Tx, login string, through *string, roots []string) ([]string, error) {
	rows, err := tx.Query(ctx, `
		update user_threads set dismissed_at = null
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

// MuteConversations mutes each conversation that one of the posts roots begins, and answers each first post that it
// changed: the conversation stays dismissed while its agent replies, and each reply is read as it comes. A conversation that
// is dismissed keeps the time of its dismissal; one that is not is dismissed up to through, or up to now.
func MuteConversations(ctx context.Context, tx pgx.Tx, login string, through *string, roots []string) ([]string, error) {
	rows, err := tx.Query(ctx, `
		insert into user_threads as held (login, thread_id, kind, agent_session_id, read_through, dismissed_at, muted)
		select $1, root.id, 'comment', root.direct_session_id, root.created_at, least($2::text::timestamptz, now()), true
		from comments root
		where root.id = any($3::uuid[]) and root.direct_session_id is not null
		order by root.id
		on conflict (login, thread_id) do update
		  set dismissed_at = coalesce(held.dismissed_at, excluded.dismissed_at), muted = true
		  where held.agent_session_id is not null and not held.muted
		returning thread_id::text
	`, login, through, roots)
	if err != nil {
		return nil, fmt.Errorf("mute conversations with agents: %w", err)
	}
	muted, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("mute conversations with agents: %w", err)
	}
	return muted, nil
}

// UnmuteConversation ends the person's mute of the conversation that the post root begins, and answers the conversation's
// agent where the row moved, or "". The conversation stays dismissed until its agent replies or the person restores it.
func UnmuteConversation(ctx context.Context, tx pgx.Tx, login, root string) (string, error) {
	var session string
	err := tx.QueryRow(ctx, `
		update user_threads set muted = false
		where login = $1 and thread_id = $2 and agent_session_id is not null and muted
		returning agent_session_id`, login, root).Scan(&session)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("unmute a conversation with an agent: %w", err)
	}
	return session, nil
}
