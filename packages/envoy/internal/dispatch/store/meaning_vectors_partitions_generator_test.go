//go:build testhooks

package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestMeaningVectorPartitionsTakeTheProtectionOfTheirTable(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := t.Context()
	closeTheLaterTables(t, db, "meaning_vectors", "meaning_vectors_default")
	changeRow(t, db, `insert into projects (key, name, default_assignee) values ('MVOLD', 'Old', 'alice@example.test'), ('MVNEW', 'New', 'alice@example.test')`)
	changeRow(t, db, `create table public.meaning_vectors_p_mvold (like public.meaning_vectors including all)`)
	changeRow(t, db, `alter table public.meaning_vectors attach partition public.meaning_vectors_p_mvold for values in ('MVOLD')`)
	changeRow(t, db, `create table public.meaning_vectors_p_mvgone (like public.meaning_vectors including all)`)
	changeRow(t, db, `alter table public.meaning_vectors attach partition public.meaning_vectors_p_mvgone for values in ('MVGONE')`)
	changeRow(t, db, `alter table public.meaning_vectors_p_mvgone enable row level security`)
	changeRow(t, db, `create policy dispatch_other_roles on public.meaning_vectors_p_mvgone using (true)`)
	metadata, err := RowSecurityMetadataFor(RowSecurityClasses, "meaning_vectors")
	if err != nil {
		t.Fatal(err)
	}
	faults := func(table string) []string {
		t.Helper()
		var found []string
		if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
			differences, err := contentPolicyDifferences(ctx, tx, table, metadata.Policies)
			if err != nil {
				return err
			}
			found = differences
			var secured bool
			if err := tx.QueryRow(ctx, `select c.relrowsecurity from pg_class c where c.oid = $1::regclass`, "public."+table).Scan(&secured); err != nil {
				return err
			}
			if !secured {
				found = append(found, table+" has no row security")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		return found
	}
	for _, table := range []string{"meaning_vectors_p_mvold", "meaning_vectors_p_mvgone"} {
		if len(faults(table)) == 0 {
			t.Fatalf("control: %s, made as an earlier release makes it, already has the protection of its table", table)
		}
	}
	for pass := range 2 {
		if err := db.EnsureMeaningVectorPartitions(ctx); err != nil {
			t.Fatal(err)
		}
		for _, table := range []string{"meaning_vectors_p_mvold", "meaning_vectors_p_mvgone", "meaning_vectors_p_mvnew"} {
			for _, fault := range faults(table) {
				t.Errorf("after pass %d: %s", pass+1, fault)
			}
		}
	}
}
