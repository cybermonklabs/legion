package store

import (
	"context"
	"slices"
	"testing"
)

const deliveryRetiredReconcileProgressVersion = 20261223225026

// The progress of the merged-pull-request search, the deploy-run listing and the deploy backfills
// goes, and the progress of the pull-request checks listing and its backfill stays.
func TestTheRetiredReconcileProgressMigrationKeepsOnlyTheStepsStillRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, deliveryRetiredReconcileProgressVersion-1)
	for _, step := range []string{
		"merged_pull_requests/installation/7", "merged_pull_requests/installation/8",
		"runs/deploy", "backfill/runs/deploy", "backfill/created_at/deploy",
		"runs/pr_checks", "backfill/runs/pr_checks",
		"runs/deploy/production",
	} {
		if _, err := store.Pool.Exec(ctx, `insert into delivery_reconcile_progress (step, scope, through) values ($1, 'acme/widgets', now())`, step); err != nil {
			t.Fatalf("seed %s before the migration: %v", step, err)
		}
	}
	if err := store.migrate(ctx, migrationsThrough(t, deliveryRetiredReconcileProgressVersion)); err != nil {
		t.Fatalf("apply the retired-progress migration: %v", err)
	}
	rows, err := store.Pool.Query(ctx, `select step from delivery_reconcile_progress order by step`)
	if err != nil {
		t.Fatal(err)
	}
	var kept []string
	for rows.Next() {
		var step string
		if err := rows.Scan(&step); err != nil {
			t.Fatal(err)
		}
		kept = append(kept, step)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if want := []string{"backfill/runs/pr_checks", "runs/pr_checks"}; !slices.Equal(kept, want) {
		t.Errorf("progress rows after the migration = %q, want %q", kept, want)
	}
}
