package store

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

func TestWorkflowMergeInclusionMigrationScopesSavedAnswers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := openTestStore(t).Pool
	const insert = `insert into workflow_merge_inclusions (repo, reported_sha, head_sha, merge_sha, included)
		values ($1, $2, $3, $4, $5)`
	for _, key := range [][4]string{
		{"acme/widgets", "reported", "head", "merge"},
		{"acme/other", "reported", "head", "merge"},
		{"acme/widgets", "other-report", "head", "merge"},
		{"acme/widgets", "reported", "other-head", "merge"},
		{"acme/widgets", "reported", "head", "other-merge"},
	} {
		if _, err := pool.Exec(ctx, insert, key[0], key[1], key[2], key[3], true); err != nil {
			t.Fatalf("store evidence for %v: %v", key, err)
		}
	}
	var refusal *pgconn.PgError
	if _, err := pool.Exec(ctx, insert, "acme/widgets", "reported", "head", "merge", false); !errors.As(err, &refusal) || refusal.Code != "23505" {
		t.Fatalf("write a second answer for the same delivery = %v, want a unique violation", err)
	}
	if _, err := pool.Exec(ctx, insert, "acme/widgets", "other-report", "other-head", "other-merge", nil); !errors.As(err, &refusal) || refusal.Code != "23502" {
		t.Fatalf("write an unanswered comparison = %v, want a not-null violation", err)
	}
}
