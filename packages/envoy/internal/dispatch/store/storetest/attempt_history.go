package storetest

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// AttemptHistory runs write, whose statements insert delivery attempts, as a build that reserves
// no address wrote them before this release armed its mirror, and then gives each attempt the
// address the copy gives such history: a message with no comment is carried whole, and an attempt
// left without its alias or its witness is assigned one. On a database whose migrations have not
// armed the mirror it runs write alone, and the copy carries what write left. It is for a
// fixture's rows alone. A test of a writer goes through the writer, whose attempts the checks on
// both delivery tables hold to a reservation.
func AttemptHistory(ctx context.Context, pool *store.Pool, write func(pgx.Tx) error) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return fmt.Errorf("begin the attempt history: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := AttemptHistoryIn(ctx, tx, write); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// AttemptHistoryIn is AttemptHistory in the caller's transaction.
func AttemptHistoryIn(ctx context.Context, tx pgx.Tx, write func(pgx.Tx) error) error {
	armed, err := mirrorArmed(ctx, tx)
	if err != nil {
		return err
	}
	if !armed {
		return write(tx)
	}
	if _, err := tx.Exec(ctx, `update public.mirror_carry_armed set armed = false`); err != nil {
		return fmt.Errorf("unarm the mirror for the attempt history: %w", err)
	}
	if err := write(tx); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `update public.mirror_carry_armed set armed = true`); err != nil {
		return fmt.Errorf("arm the mirror after the attempt history: %w", err)
	}
	if _, err := tx.Exec(ctx, `do $$
		declare
		  v_saved text := public.mirror_enter();
		  v_message uuid;
		begin
		  for v_message in select m.id from public.messages m
		    where not exists (select from public.comments c where c.id = m.id) order by m.created_at, m.id loop
		    perform public.mirror_carry_message(v_message);
		  end loop;
		  perform public.mirror_leave(v_saved);
		end $$`); err != nil {
		return fmt.Errorf("carry the messages of the attempt history: %w", err)
	}
	return assignHistory(ctx, tx)
}

func mirrorArmed(ctx context.Context, tx pgx.Tx) (bool, error) {
	var armed bool
	if err := tx.QueryRow(ctx, `select pg_catalog.to_regclass('public.mirror_carry_armed') is not null`).Scan(&armed); err != nil {
		return false, fmt.Errorf("find the mirror's arm: %w", err)
	}
	if !armed {
		return false, nil
	}
	if err := tx.QueryRow(ctx, `select armed from public.mirror_carry_armed`).Scan(&armed); err != nil {
		return false, fmt.Errorf("read the mirror's arm: %w", err)
	}
	return armed, nil
}

// ExecAttempts is pool.Exec for one statement of an attempt history.
func ExecAttempts(ctx context.Context, pool *store.Pool, statement string, args ...any) (pgconn.CommandTag, error) {
	var tag pgconn.CommandTag
	err := AttemptHistory(ctx, pool, func(tx pgx.Tx) error {
		var err error
		tag, err = tx.Exec(ctx, statement, args...)
		return err
	})
	return tag, err
}

// QueryAttempts is pool.QueryRow for one statement of an attempt history, which runs at Scan.
func QueryAttempts(ctx context.Context, pool *store.Pool, statement string, args ...any) pgx.Row {
	return attemptHistoryRow{ctx: ctx, pool: pool, statement: statement, args: args}
}

type attemptHistoryRow struct {
	ctx       context.Context
	pool      *store.Pool
	statement string
	args      []any
}

func (row attemptHistoryRow) Scan(destinations ...any) error {
	return AttemptHistory(row.ctx, row.pool, func(tx pgx.Tx) error {
		return tx.QueryRow(row.ctx, row.statement, row.args...).Scan(destinations...)
	})
}

type unassignedAttempt struct {
	Post, Target string
	Attempt      int
}

func assignHistory(ctx context.Context, tx pgx.Tx) error {
	messages, err := readUnassigned(ctx, tx, `
		select d.message_id::text as post, coalesce(m.target, '') as target, d.attempt
		from public.message_deliveries d join public.messages m on m.id = d.message_id
		where d.comment_target is null order by d.message_id, d.attempt`)
	if err != nil {
		return err
	}
	comments, err := readUnassigned(ctx, tx, `
		select comment_id::text as post, target, attempt from public.comment_deliveries
		where post_attempt is null order by comment_id, created_at, target, attempt`)
	if err != nil {
		return err
	}
	var posts []string
	for _, attempts := range [][]unassignedAttempt{messages, comments} {
		for _, attempt := range attempts {
			posts = append(posts, attempt.Post)
		}
	}
	if len(posts) == 0 {
		return nil
	}
	if active, err := store.EnterPostAttemptWrite(ctx, tx, posts); err != nil || !active {
		return errors.Join(fmt.Errorf("enter the attempt history: active %t", active), err)
	}
	for _, attempt := range messages {
		var alias, number int
		if err := tx.QueryRow(ctx, `select post_attempt, comment_attempt from public.reserve_post_attempt($1, $2)`,
			attempt.Post, attempt.Target).Scan(&alias, &number); err != nil {
			return fmt.Errorf("reserve attempt %d of message %s: %w", attempt.Attempt, attempt.Post, err)
		}
		if alias != attempt.Attempt {
			return fmt.Errorf("the history writes attempt %d of message %s, whose next attempt is %d", attempt.Attempt, attempt.Post, alias)
		}
		if _, err := tx.Exec(ctx, `update public.message_deliveries set comment_target = $3, comment_attempt = $4
			where message_id = $1 and attempt = $2`, attempt.Post, attempt.Attempt, attempt.Target, number); err != nil {
			return fmt.Errorf("give attempt %d of message %s its address: %w", attempt.Attempt, attempt.Post, err)
		}
	}
	for _, attempt := range comments {
		if _, err := tx.Exec(ctx, `select public.assign_comment_attempt_alias($1, $2, $3)`,
			attempt.Post, attempt.Target, attempt.Attempt); err != nil {
			return fmt.Errorf("give attempt %d of comment %s to %s its alias: %w", attempt.Attempt, attempt.Post, attempt.Target, err)
		}
	}
	return nil
}

func readUnassigned(ctx context.Context, tx pgx.Tx, query string) ([]unassignedAttempt, error) {
	rows, err := tx.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("read the attempts the history leaves unassigned: %w", err)
	}
	attempts, err := pgx.CollectRows(rows, pgx.RowToStructByName[unassignedAttempt])
	if err != nil {
		return nil, fmt.Errorf("read the attempts the history leaves unassigned: %w", err)
	}
	return attempts, nil
}
