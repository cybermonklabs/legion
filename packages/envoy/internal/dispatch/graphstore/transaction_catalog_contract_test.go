package graphstore

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// requireGraphCatalogContract compares type OIDs, nullability and key attribute numbers from the
// live catalog. The compact specifications are column=type, with ! for NOT NULL. They list every
// column, not just the ones current tests happen to read.
func requireGraphCatalogContract(t *testing.T, db *store.Store) {
	t.Helper()
	ctx := context.Background()
	columns := map[string]string{
		"graph_transactions":       "id=uuid! xid=xid8! opened_at=timestamptz! writer_kind=text! person_id=text session_id=text session_proven=boolean! acting_credential_id=text service=text summary=text seq_floor=bigint! event_floor=bigint! tuples_inserted_floor=bigint heads_updated_floor=bigint node_mode_events=boolean! protocol=integer! discovery=text!",
		"graph_commit_positions":   "commit_position=bigint! transaction_id=uuid! sealed_at=timestamptz!",
		"graph_tuple_transactions": "seq=bigint! transaction_id=uuid! commit_position=bigint!",
		"graph_document_gates":     "document_id=text!",
		"graph_node_heads":         "kind=text! id=text! locked_xid=xid8 last_seq=bigint! last_transaction_id=uuid last_changed_at=timestamptz last_position=bigint",
		"graph_relation_heads":     "from_kind=text! from_id=text! kind=text! to_kind=text! to_id=text! seq=bigint! asserted=boolean! transaction_id=uuid commit_position=bigint",
		"graph_value_heads":        "from_kind=text! from_id=text! kind=text! seq=bigint! asserted=boolean! transaction_id=uuid commit_position=bigint",
		"graph_head_state":         "singleton=boolean! phase=text! legacy_through=bigint! boundary=bigint! legacy_at_boundary=bigint! arrivals_at_publish=bigint! coverage_kind=text coverage_id=text coverage_complete=boolean!",
		"graph_horizon":            "id=smallint! safe=bigint! safe_at=timestamptz! updated_at=timestamptz!",
		"graph_legacy_arrivals":    "kind=text! id=text! arrival_id=bigint! seen_at=timestamptz!",
		"graph_read_epochs":        "boundary=bigint! legacy_cutoff=bigint! transaction_id=uuid!",
		"graph_transaction_events": "event_id=bigint! transaction_id=uuid! commit_position=bigint!",
	}
	for table, spec := range columns {
		fields := strings.Fields(spec)
		var count int
		if err := db.Pool.QueryRow(ctx, `select count(*) from pg_attribute where attrelid=$1::regclass and attnum>0 and not attisdropped`, table).Scan(&count); err != nil || count != len(fields) {
			t.Fatalf("%s column count=%d want %d: %v", table, count, len(fields), err)
		}
		for _, field := range fields {
			name, typ, _ := strings.Cut(field, "=")
			notNull := strings.HasSuffix(typ, "!")
			typ = strings.TrimSuffix(typ, "!")
			var correctType, actualNotNull bool
			if err := db.Pool.QueryRow(ctx, `select atttypid=$3::regtype, attnotnull from pg_attribute where attrelid=$1::regclass and attname=$2 and not attisdropped`, table, name, typ).Scan(&correctType, &actualNotNull); err != nil || !correctType || actualNotNull != notNull {
				t.Fatalf("%s.%s type=%s correct=%v notnull=%v want %v: %v", table, name, typ, correctType, actualNotNull, notNull, err)
			}
		}
	}
	primary := map[string][]string{
		"graph_transactions": {"id"}, "graph_commit_positions": {"commit_position"}, "graph_tuple_transactions": {"seq"},
		"graph_document_gates": {"document_id"}, "graph_node_heads": {"kind", "id"},
		"graph_relation_heads": {"from_kind", "from_id", "kind", "to_kind", "to_id"},
		"graph_value_heads":    {"from_kind", "from_id", "kind"}, "graph_head_state": {"singleton"},
		"graph_horizon": {"id"}, "graph_legacy_arrivals": {"kind", "id"}, "graph_read_epochs": {"boundary"}, "graph_transaction_events": {"event_id"},
	}
	for table, want := range primary {
		var got []string
		if err := db.Pool.QueryRow(ctx, `select array(select a.attname::text from pg_constraint p cross join lateral unnest(p.conkey) with ordinality k(attnum,ord) join pg_attribute a on a.attrelid=p.conrelid and a.attnum=k.attnum where p.conrelid=$1::regclass and p.contype='p' order by k.ord)`, table).Scan(&got); err != nil || !slices.Equal(got, want) {
			t.Fatalf("%s primary key=%v want %v: %v", table, got, want, err)
		}
	}
	for _, tc := range []struct{ table, column string }{{"graph_commit_positions", "transaction_id"}, {"graph_read_epochs", "transaction_id"}, {"graph_transactions", "xid"}} {
		var unique bool
		if err := db.Pool.QueryRow(ctx, `select exists(select from pg_index i join pg_attribute a on a.attrelid=i.indrelid and a.attnum=i.indkey[0] where i.indrelid=$1::regclass and i.indisunique and i.indisvalid and i.indnkeyatts=1 and a.attname=$2)`, tc.table, tc.column).Scan(&unique); err != nil || !unique {
			t.Fatalf("%s.%s unique=%v: %v", tc.table, tc.column, unique, err)
		}
	}
	for _, tc := range []struct {
		index   string
		columns []string
	}{
		{"graph_relation_heads_reverse", []string{"to_kind", "to_id", "kind"}},
		{"graph_transaction_events_position", []string{"commit_position", "event_id"}},
	} {
		var got []string
		if err := db.Pool.QueryRow(ctx, `select array(select a.attname::text from pg_index i cross join lateral unnest(i.indkey) with ordinality k(attnum,ord) join pg_attribute a on a.attrelid=i.indrelid and a.attnum=k.attnum where i.indexrelid=$1::regclass order by k.ord)`, tc.index).Scan(&got); err != nil || !slices.Equal(got, tc.columns) {
			t.Fatalf("%s indexed columns=%v: %v", tc.index, got, err)
		}
	}
	var positionFirst bool
	if err := db.Pool.QueryRow(ctx, `select exists(select from pg_index i join pg_attribute a on a.attrelid=i.indrelid and a.attnum=i.indkey[0] where i.indrelid='graph_tuple_transactions'::regclass and a.attname='commit_position')`).Scan(&positionFirst); err != nil || positionFirst {
		t.Fatalf("tuple associations position-first index=%v: %v", positionFirst, err)
	}
	var cCollation bool
	if err := db.Pool.QueryRow(ctx, `select attcollation='"C"'::regcollation from pg_attribute where attrelid='graph_document_gates'::regclass and attname='document_id'`).Scan(&cCollation); err != nil || !cCollation {
		t.Fatalf("document gate C collation=%v: %v", cCollation, err)
	}
}
