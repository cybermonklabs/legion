package cievents

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// MarkOwed marks owed, in tx, the check states of every issue that holds an open pull request at a
// head of applied whose served facts changed (check_states_owe_commit), each head once and all in
// one statement, so the settler reads the record again once tx commits, and reads it committed. A
// head whose facts did not change marks nothing. Where applied changed the CI lane itself (Lane),
// which decides whether any head reads whole, it marks every issue that holds an open pull request
// (MarkOpenHeadsOwed) as well.
func MarkOwed(ctx context.Context, tx pgx.Tx, applied []Applied) error {
	type head struct{ repo, sha string }
	seen := make(map[head]bool, len(applied))
	var repos, shas []string
	lane := false
	for _, a := range applied {
		lane = lane || a.Changed && a.Lane
		key := head{strings.ToLower(a.Repo), a.SHA}
		if !a.Changed || key.repo == "" || key.sha == "" || seen[key] {
			continue
		}
		seen[key] = true
		repos, shas = append(repos, key.repo), append(shas, key.sha)
	}
	if len(repos) > 0 {
		if _, err := tx.Exec(ctx, `select check_states_owe_commit(h.repo, h.sha) from unnest($1::text[], $2::text[]) as h (repo, sha)`,
			repos, shas); err != nil {
			return fmt.Errorf("cievents: mark the check states owed at the heads the batch changed: %w", err)
		}
	}
	if lane {
		return MarkOpenHeadsOwed(ctx, tx)
	}
	return nil
}

// execer is what MarkOpenHeadsOwed writes through: a pool or a transaction.
type execer interface {
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}

// MarkOpenHeadsOwed marks owed the check states of every issue that holds an open pull request,
// attributed (its head row's issue) or linked (a link of the issue names it, in any case of its
// repository's name, matched by refs.PullRequestURLPattern), once each, in one statement: the
// backfill migration's (20261206090025_check_states_backfill). It runs where the record's answer at
// every head may change with no fact of a head: a take-over of the delivery durable, before it
// changes the durable (delivery's heldDurable.beforeTakeOver); the CI intake once it has bound its
// durable under its hold, before it applies a message (delivery's CIIntake.tryBind), which covers a
// settlement a holder before acknowledged with no mark, as a build before these marks does; and a
// lane control that applies (MarkOwed). Its cost is one settle of each such issue; a settle that
// finds a state unchanged publishes nothing.
func MarkOpenHeadsOwed(ctx context.Context, q execer) error {
	if _, err := q.Exec(ctx, `
		select check_states_owe(owed.issue_key)
		from (
		  select h.issue_key from pull_request_heads h
		  where h.state = 'open' and h.issue_key is not null
		  union
		  select l.issue_key
		  from (
		    select issue_key, regexp_match(url, '`+refs.PullRequestURLPattern+`') as part
		    from issue_external_links
		  ) l
		  join pull_request_heads h
		    on lower(h.repo) = any(check_states_repo_spellings(lower(l.part[1] || '/' || l.part[2])))
		   and h.number = l.part[3]::integer and h.state = 'open'
		  where l.part is not null and l.part[2] not in ('.', '..')
		) owed
		order by owed.issue_key`); err != nil {
		return fmt.Errorf("mark the check states of every issue holding an open pull request owed: %w", err)
	}
	return nil
}
