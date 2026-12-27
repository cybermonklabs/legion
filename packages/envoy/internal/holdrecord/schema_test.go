package holdrecord_test

import (
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/holdrecord/holdrecordtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(holdrecordtest.Main(m)) }

func TestTheHoldTablesHoldNothingThatACopyLeavesOut(t *testing.T) {
	t.Parallel()
	pool := holdrecordtest.Template(t)
	read := func(statement string, args ...any) []string {
		t.Helper()
		rows, err := pool.Query(testwait.Context(t), statement, args...)
		if err != nil {
			t.Fatal(err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return found
	}
	if tables := read(`select tablename from pg_tables where schemaname = $1 and tablename like 'nats\_%' order by 1`, storetest.Schema); !slices.Equal(tables, holdrecordtest.Tables) {
		t.Errorf("the broker's hold tables are %q, and each Broker copies %q", tables, holdrecordtest.Tables)
	}
	const held = " any(select format('%I.%I', $1::text, name)::regclass from unnest($2::text[]) name)"
	for what, statement := range map[string]string{
		"trigger":     "select tgrelid::regclass::text || ' ' || tgname from pg_trigger where not tgisinternal and tgrelid =" + held,
		"foreign key": "select conrelid::regclass::text || ' ' || conname from pg_constraint where contype = 'f' and (conrelid =" + held + " or confrelid =" + held + ")",
		"rule":        "select ev_class::regclass::text || ' ' || rulename from pg_rewrite where ev_class =" + held,
		"policy":      "select polrelid::regclass::text || ' ' || polname from pg_policy where polrelid =" + held,
		"privilege":   "select oid::regclass::text || ' ' || relacl::text from pg_class where relacl is not null and oid =" + held,
		"row":         "select oid::regclass::text from pg_class where pg_relation_size(oid) > 0 and oid =" + held,
	} {
		if found := read(statement, storetest.Schema, holdrecordtest.Tables); len(found) != 0 {
			t.Errorf("a hold table has a %s, which create table like leaves out of each Broker's copy: %q", what, found)
		}
	}
}
