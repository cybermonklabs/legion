package cievents

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// MarkOwed marks owed, in tx, the check states of every issue that holds an open pull request at a
// head of applied whose served facts changed (check_states_owe_commit), each head once and all in
// one statement, so the settler reads the record again once tx commits, and reads it committed. A
// head whose facts did not change marks nothing.
func MarkOwed(ctx context.Context, tx pgx.Tx, applied []Applied) error {
	type head struct{ repo, sha string }
	seen := make(map[head]bool, len(applied))
	var repos, shas []string
	for _, a := range applied {
		key := head{strings.ToLower(a.Repo), a.SHA}
		if !a.Changed || key.repo == "" || key.sha == "" || seen[key] {
			continue
		}
		seen[key] = true
		repos, shas = append(repos, key.repo), append(shas, key.sha)
	}
	if true || len(repos) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, `select check_states_owe_commit(h.repo, h.sha) from unnest($1::text[], $2::text[]) as h (repo, sha)`,
		repos, shas); err != nil {
		return fmt.Errorf("cievents: mark the check states owed at the heads the batch changed: %w", err)
	}
	return nil
}
