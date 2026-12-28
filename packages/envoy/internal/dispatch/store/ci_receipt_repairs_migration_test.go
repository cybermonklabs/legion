package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// receiptRepairMigrations are the receipt repair's migrations, newest first, the order their down
// files run in.
var receiptRepairMigrations = []struct {
	version int64
	name    string
}{
	{20261228225832, "20261228225832_ci_loss_recovery_scan"},
	{20261228225831, "20261228225831_ci_receipt_debts_open"},
	{20261228225830, "20261228225830_ci_receipt_repairs"},
}

// beforeReceiptRepairs is the last migration before the receipt repair's.
const beforeReceiptRepairs = 20261228151438

// receiptRepairObjects is every object the receipt repair's migrations add, sorted.
var receiptRepairObjects = []string{
	"ci_loss_range_finished", "ci_loss_recovery_scan", "ci_receipt_claim_gen", "ci_receipt_covered",
	"ci_receipt_debts.covered_seq", "ci_receipt_debts_open", "ci_receipt_ended", "ci_receipt_ends", "ci_receipt_owed",
	"ci_receipt_owes", "ci_receipt_proofs", "ci_receipt_repair_drained", "ci_receipt_repairs",
	"server_process_ci_receipt_repair",
}

// presentReceiptRepairObjects is each object of receiptRepairObjects the database holds, sorted.
func presentReceiptRepairObjects(t *testing.T, st *Store) []string {
	t.Helper()
	rows, err := st.Pool.Query(t.Context(), `select n from unnest($1::text[]) as n
		where case when strpos(n, '.') = 0 then to_regclass('public.' || n) end is not null
		union all select 'ci_receipt_debts.covered_seq' where exists (select from information_schema.columns
			where table_schema = 'public' and table_name = 'ci_receipt_debts' and column_name = 'covered_seq')
		union all select distinct p.proname::text from pg_proc p join pg_namespace s on s.oid = p.pronamespace
			where s.nspname = 'public' and p.proname = any($1::text[])
		order by 1`, receiptRepairObjects)
	if err != nil {
		t.Fatal(err)
	}
	present, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return present
}

// The receipt repair's migrations run up, down and up again, on a database that took this tree's
// whole history and on one that served the release before them with a receipt it marked. Each up
// leaves every object the repair names; the down files, run newest first as an operator runs them,
// leave none and keep the receipt with the release before's marks; the runner then applies the
// three again.
func TestTheReceiptRepairMigrationsRunUpAndDownOnBothHistories(t *testing.T) {
	t.Parallel()
	for _, history := range []struct {
		name string
		open func(*testing.T) *Store
	}{
		{name: "this tree's history", open: OpenLatestMigratedTestStore},
		{name: "the release before served first", open: func(t *testing.T) *Store {
			return openMigratedTestStore(t, beforeReceiptRepairs)
		}},
	} {
		t.Run(history.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := history.open(t)
			if _, err := st.Pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context,
				attempt, delivery_guid, stream_epoch, raw_seq, received_at, claimed_through, answered_through)
				values ('acme/app', 1, 'abc', 'check_run', 1, '', 0, 'marked', 1, 1, now(), 2, 2)`); err != nil {
				t.Fatalf("store a receipt the release before marked: %v", err)
			}
			marks := func(when string) {
				t.Helper()
				var claimed, answered int64
				if err := st.Pool.QueryRow(ctx, `select claimed_through, answered_through from ci_receipt_debts
					where delivery_guid = 'marked'`).Scan(&claimed, &answered); err != nil || claimed != 2 || answered != 2 {
					t.Fatalf("%s the marked receipt holds claim %d and answer %d, %v; want both 2", when, claimed, answered, err)
				}
			}
			if err := st.Migrate(ctx); err != nil {
				t.Fatalf("migrate: %v", err)
			}
			if got := presentReceiptRepairObjects(t, st); !slices.Equal(got, receiptRepairObjects) {
				t.Fatalf("after the up files the database holds %v, want %v", got, receiptRepairObjects)
			}
			conn, err := pgx.ConnectConfig(ctx, st.Pool.Config().ConnConfig)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
			for _, m := range receiptRepairMigrations {
				text, err := migrationFiles.ReadFile("migrations/" + m.name + ".down.sql")
				if err != nil {
					t.Fatal(err)
				}
				if err := runDownFile(ctx, conn, m.name+".down.sql", string(text)); err != nil {
					t.Fatalf("run %s.down.sql: %v", m.name, err)
				}
				if _, err := st.Pool.Exec(ctx, `delete from schema_migrations where version = $1`, m.version); err != nil {
					t.Fatalf("delete the version row of %s: %v", m.name, err)
				}
			}
			if got := presentReceiptRepairObjects(t, st); len(got) != 0 {
				t.Fatalf("after the down files the database still holds %v", got)
			}
			marks("after the down files")
			if err := st.Migrate(ctx); err != nil {
				t.Fatalf("migrate again after the down files: %v", err)
			}
			if got := presentReceiptRepairObjects(t, st); !slices.Equal(got, receiptRepairObjects) {
				t.Fatalf("after the up files ran again the database holds %v, want %v", got, receiptRepairObjects)
			}
			marks("after the up files ran again")
		})
	}
}
