package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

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
	"ci_receipt_version_reopens", "server_process_ci_receipt_repair",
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

// releaseBeforeReceiptUpsert is the CI intake's receipt upsert of the release before the receipt
// repair's migrations (cievents.applyReceipt at 20261228151438), which knows nothing of
// covered_seq.
const releaseBeforeReceiptUpsert = `insert into ci_receipt_debts
	(repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq,
		received_at, claimed_through, answered_through, receipt_seq, raw_stream, status_created_at, status_id, claim_versioned)
	select $1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, held.claimed, held.answered, $12, $13, $15, $16, held.versioned
	from (
		select coalesce(max(claimed_through), 0) as claimed, coalesce(max(answered_through), 0) as answered,
			coalesce((array_agg(claim_versioned order by claimed_through desc, claim_versioned desc))[1], false) as versioned
		from ci_receipt_debts where repo = $1 and head_sha = $3 and kind = $4 and object_id = $5
			and context = $6 and attempt = $7 and stream_epoch = $9 and raw_stream = $13
			and (status_created_at, coalesce(status_id, 0)) is not distinct from ($15::timestamptz, coalesce($16::bigint, 0))
	) held
	where not exists (
		select 1 from applied_deliveries a where a.delivery_id = $8 and a.effect = 'ci_' || $4
			and not exists (select 1 from ci_event_held h where h.delivery_id = a.delivery_id and h.effect = a.effect))
		and not exists (
			select 1 from ci_receipt_debts o where o.repo = $1 and o.head_sha = $3 and o.kind = $4 and o.object_id = $5
				and o.context = $6 and o.attempt = $7 and o.delivery_guid = $8 and o.stream_epoch <> $9
				and o.raw_seq <= o.answered_through)
	on conflict (repo, head_sha, kind, object_id, context, attempt, stream_epoch, delivery_guid) do update
		set raw_seq = least(ci_receipt_debts.raw_seq, excluded.raw_seq),
			receipt_seq = case when excluded.raw_seq < ci_receipt_debts.raw_seq then excluded.receipt_seq else ci_receipt_debts.receipt_seq end,
			status_created_at = coalesce(ci_receipt_debts.status_created_at, excluded.status_created_at),
			status_id = coalesce(ci_receipt_debts.status_id, excluded.status_id),
			answered_through = case when ci_receipt_debts.status_created_at is null and excluded.status_created_at is not null
				then 0 else ci_receipt_debts.answered_through end,
			claimed_through = case when ci_receipt_debts.status_created_at is null and excluded.status_created_at is not null
				then 0 else ci_receipt_debts.claimed_through end,
			claim_versioned = ci_receipt_debts.claim_versioned and not (ci_receipt_debts.status_created_at is null
				and excluded.status_created_at is not null),
			recovery_checked = ci_receipt_debts.recovery_checked and not (ci_receipt_debts.status_created_at is null
				and excluded.status_created_at is not null),
			read_attempts = case when ci_receipt_debts.status_created_at is null and excluded.status_created_at is not null
				then 0 else ci_receipt_debts.read_attempts end
		where $14 and ci_receipt_debts.raw_stream = excluded.raw_stream
			and (excluded.raw_seq < ci_receipt_debts.raw_seq
				or (ci_receipt_debts.status_created_at is null and excluded.status_created_at is not null))`

// The release before's receipt upsert, run as that release runs it after a rollback, opens a row
// this release marked covered once it learns the row's status version (ci_receipt_version_reopens),
// and leaves the mark of a row whose version it does not change (the control: its update runs too).
func TestAVersionTheReleaseBeforeLearnsOpensAMarkedReceipt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := OpenLatestMigratedTestStore(t)
	if _, err := st.Pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context,
		attempt, delivery_guid, stream_epoch, raw_seq, received_at, raw_stream, covered_seq)
		values ('acme/app', 1, 'abc', 'status', 0, 'ci/learns', 0, 'learns', 1, 5, now(), 'ENVOY_CI_COPIES', 5),
			('acme/app', 1, 'abc', 'status', 0, 'ci/keeps', 0, 'keeps', 1, 5, now(), 'ENVOY_CI_COPIES', 5)`); err != nil {
		t.Fatalf("store two marked receipts: %v", err)
	}
	created, id := time.Now().UTC().Truncate(time.Second), int64(7)
	for _, r := range []struct {
		context, delivery string
		rawSeq            int64
		created           *time.Time
		id                *int64
	}{
		{context: "ci/learns", delivery: "learns", rawSeq: 6, created: &created, id: &id},
		{context: "ci/keeps", delivery: "keeps", rawSeq: 4},
	} {
		if err := pgx.BeginFunc(ctx, st.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `select set_config('dispatch.ci_receipt_rule', 'status_version', true)`); err != nil {
				return err
			}
			tag, err := tx.Exec(ctx, releaseBeforeReceiptUpsert, "acme/app", int64(1), "abc", "status", int64(0), r.context,
				int64(0), r.delivery, int64(1), r.rawSeq, time.Now(), int64(10), "ENVOY_CI_COPIES", true, r.created, r.id)
			if err == nil && tag.RowsAffected() != 1 {
				err = fmt.Errorf("the upsert changed %d rows, want 1", tag.RowsAffected())
			}
			return err
		}); err != nil {
			t.Fatalf("the release before's upsert of %s: %v", r.delivery, err)
		}
	}
	for delivery, want := range map[string]int64{"learns": 0, "keeps": 5} {
		var covered int64
		if err := st.Pool.QueryRow(ctx, `select covered_seq from ci_receipt_debts where delivery_guid = $1`, delivery).
			Scan(&covered); err != nil || covered != want {
			t.Errorf("after the release before's upsert the receipt %s holds covered_seq %d, %v; want %d", delivery, covered, err, want)
		}
	}
}
