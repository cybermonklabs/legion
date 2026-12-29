package store

import (
	"testing"

	"github.com/jackc/pgerrcode"
)

// deployReceiptReaderCensus names each column of the three tables of
// 20261229064715_deploy_receipts that dispatch_reader cannot read. The tables hold a repository, a
// program, a deploys row id, an Apply's workflow identifiers, its archive digest, what the write
// observed about the order and two times: no credential, so the read role reads all of them, and
// the migration grants each column by name. Take the grant block out of the up file and this
// census names every column of the three tables.
const deployReceiptReaderCensus = `select coalesce(string_agg(name, ', ' order by name), '') from (
  select c.relname || '.' || a.attname as name
    from pg_class c join pg_namespace n on n.oid = c.relnamespace
    join pg_attribute a on a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped
   where n.nspname = 'public'
     and c.relname in ('deploy_current', 'deploy_current_switch', 'deploy_receipts')
     and not has_column_privilege('dispatch_reader', c.oid, a.attnum, 'SELECT')) ungranted`

// TestTheReadRoleReadsEveryDeployReceiptColumn measures the grant two ways: the catalog says the
// role may read every column, and a member of the role reads each table. The planted column is the
// control for both: a column that no migration grants appears in the census and its read is
// refused, in the same run, so a clean result cannot come from a census or a read that sees
// nothing.
func TestTheReadRoleReadsEveryDeployReceiptColumn(t *testing.T) {
	t.Parallel()
	st := openEmptyTestStore(t)
	if err := st.MigrateForServing(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := readText(t, st, deployReceiptReaderCensus); got != "" {
		t.Errorf("dispatch_reader cannot read %s; 20261229064715_deploy_receipts grants each column of the three tables", got)
	}
	tx := readerTx(t, st)
	role := readerProbeRole(t, tx)
	for _, query := range []string{
		"select repo, program, deploy_id from public.deploy_current limit 1",
		"select singleton, switched_at from public.deploy_current_switch limit 1",
		"select deploy_id, repo, program, origin_repository_id, run_id, run_attempt, record_key," +
			" archive_digest, order_outcome, stored_at from public.deploy_receipts limit 1",
	} {
		if err := readAs(t, tx, role, query); err != nil {
			t.Errorf("%s as a member of dispatch_reader: %v", query, err)
		}
	}
	readerSQL(t, tx, "alter table public.deploy_receipts add column planted_fingerprint text")
	var left string
	if err := tx.QueryRow(t.Context(), deployReceiptReaderCensus).Scan(&left); err != nil {
		t.Fatalf("the census over the planted column: %v", err)
	}
	if left != "deploy_receipts.planted_fingerprint" {
		t.Errorf("control: with a column no migration grants the census reads %q, want deploy_receipts.planted_fingerprint", left)
	}
	if err := readAs(t, tx, role, "select planted_fingerprint from public.deploy_receipts limit 1"); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Errorf("control: a column no migration grants reads %v to a member of dispatch_reader, want permission denied", err)
	}
}
