package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// LegacyAttempt translates a target-local comment attempt to its post-wide legacy address.
func LegacyAttempt(ctx context.Context, tx pgx.Tx, post, target string, n int) (int, error) {
	var k int
	err := tx.QueryRow(ctx, `
		select post_attempt
		from public.comment_deliveries
		where comment_id = $1 and target = $2 and attempt = $3 and post_attempt is not null
	`, post, target, n).Scan(&k)
	return k, err
}

// CommentAttempt translates a post-wide legacy attempt to its stored target and target-local number.
func CommentAttempt(ctx context.Context, tx pgx.Tx, post string, k int) (string, int, error) {
	var target string
	var n int
	err := tx.QueryRow(ctx, `
		select target, attempt
		from public.comment_deliveries
		where comment_id = $1 and post_attempt = $2
	`, post, k).Scan(&target, &n)
	return target, n, err
}
