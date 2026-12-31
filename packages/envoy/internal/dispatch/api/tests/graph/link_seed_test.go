//go:build testhooks

package graph_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
)

func writeLinkSeedIssues(t testing.TB, tx pgx.Tx, project string) apitest.LinkSeedIssues {
	t.Helper()
	ctx := context.Background()
	issue := project + "-1"
	if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ($1, $1, 'alice')`, project); err != nil {
		t.Fatalf("link seed: create the project: %v", err)
	}
	for number, parent := range []*string{nil, &issue, nil, nil} {
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, parent_key, created_by, rank)
			values ($1 || '-' || $2::int, $1, $2::int, 'Link seed', $3, $4::jsonb, 'U')
		`, project, number+1, parent, apitest.LinkSeedAuthor); err != nil {
			t.Fatalf("link seed: create issue %d: %v", number+1, err)
		}
	}
	if _, err := tx.Exec(ctx, `
		insert into issue_links (issue_key, kind, target_key) values ($1 || '-3', 'blocked_by', $2)
	`, project, issue); err != nil {
		t.Fatalf("link seed: block an issue on the counted one: %v", err)
	}
	issues := apitest.LinkSeedIssues{Project: project, Issue: issue, Host: project + "-4"}
	for _, ask := range []*string{&issues.CitedAsk, &issues.CitingAsk} {
		if err := tx.QueryRow(ctx, `
			insert into asks (issue_key, author, question) values ($1, $2::jsonb, 'Link seed?') returning id::text
		`, issue, apitest.LinkSeedAuthor).Scan(ask); err != nil {
			t.Fatalf("link seed: create an ask: %v", err)
		}
	}
	return issues
}
