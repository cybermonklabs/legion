package graphstore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The test reads the catalog by name (to_regclass) before anything else and calls no Go symbol of
// the schema's own, so against a store without the schema it compiles and fails naming the first
// missing table.
func TestGraphSideObjectsHaveTheRequiredCatalogSemantics(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	tables := []string{"graph_transactions", "graph_commit_positions", "graph_tuple_transactions", "graph_document_gates", "graph_node_heads", "graph_relation_heads", "graph_value_heads", "graph_head_state", "graph_horizon", "graph_legacy_arrivals", "graph_read_epochs", "graph_transaction_events"}
	for _, table := range tables {
		var exists bool
		if err := db.Pool.QueryRow(ctx, `select to_regclass($1) is not null`, "public."+table).Scan(&exists); err != nil || !exists {
			t.Fatalf("required graph side table %s exists=%v: %v", table, exists, err)
		}
	}
	requireGraphCatalogContract(t, db)
	var cache int64
	if err := db.Pool.QueryRow(ctx, `select seqcache from pg_sequence where seqrelid = 'public.graph_commit_position_seq'::regclass`).Scan(&cache); err != nil || cache != 1 {
		t.Fatalf("commit position sequence CACHE = %d: %v; want 1", cache, err)
	}
	var deferred, initiallyDeferred bool
	var triggerType int
	if err := db.Pool.QueryRow(ctx, `select tgdeferrable, tginitdeferred, tgtype::integer from pg_trigger where tgrelid = 'graph_transactions'::regclass and tgname = 'graph_transactions_close'`).Scan(&deferred, &initiallyDeferred, &triggerType); err != nil || !deferred || !initiallyDeferred || triggerType != 5 {
		t.Fatalf("close trigger deferred=%v initially=%v type=%d: %v; want initially deferred AFTER INSERT FOR EACH ROW", deferred, initiallyDeferred, triggerType, err)
	}
	var forbidden int
	if err := db.Pool.QueryRow(ctx, `select count(*) from pg_constraint where contype = 'f' and conrelid = any ($1::regclass[])`, tables).Scan(&forbidden); err != nil || forbidden != 0 {
		t.Fatalf("side-table foreign keys = %d: %v; want none", forbidden, err)
	}
	for _, table := range []string{"server_processes", "dashboard_builds"} {
		var typ, def string
		var notNull, missing bool
		if err := db.Pool.QueryRow(ctx, `select format_type(a.atttypid, a.atttypmod), a.attnotnull, pg_get_expr(d.adbin, d.adrelid), a.atthasmissing from pg_attribute a join pg_attrdef d on d.adrelid = a.attrelid and d.adnum = a.attnum where a.attrelid = $1::regclass and a.attname = 'graph_transaction_protocol'`, table).Scan(&typ, &notNull, &def, &missing); err != nil || typ != "integer" || !notNull || def != "0" || !missing {
			t.Fatalf("%s protocol column type=%s notnull=%v default=%s fast-default=%v: %v", table, typ, notNull, def, missing, err)
		}
	}
	var phase string
	var cutoff, boundary int64
	if err := db.Pool.QueryRow(ctx, `select phase, legacy_through, boundary from graph_head_state where singleton`).Scan(&phase, &cutoff, &boundary); err != nil || phase != "bootstrapping" || cutoff != 0 || boundary != 0 {
		t.Fatalf("bootstrap phase=%q through=%d boundary=%d: %v", phase, cutoff, boundary, err)
	}
	for _, table := range []string{"graph_commit_positions", "graph_tuple_transactions", "graph_read_epochs", "graph_transaction_events", "graph_horizon"} {
		var n int
		if err := db.Pool.QueryRow(ctx, "select count(*) from "+table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s starts with %d rows: %v; want empty", table, n, err)
		}
	}
	for _, signature := range []string{"public.graph_tx_open(jsonb,text[],text[],text[],text[])", "public.graph_tx_lock_nodes(text[],text[])", "public.graph_tx_append_tuples(text[],text[],text[],text[],text[],boolean[])", "public.graph_tx_seal()", "public.graph_tx_migration_file()"} {
		var exists bool
		if err := db.Pool.QueryRow(ctx, `select to_regprocedure($1) is not null`, signature).Scan(&exists); err != nil || !exists {
			t.Fatalf("required function %s exists=%v: %v", signature, exists, err)
		}
	}
}

func schemaTx(t *testing.T, db *store.Store) pgx.Tx {
	t.Helper()
	tx, err := db.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func schemaOpen(tx pgx.Tx, documents, modes, kinds, ids []string) (string, error) {
	var id string
	err := tx.QueryRow(context.Background(), `select public.graph_tx_open('{"kind":"service","service":"schema-test"}'::jsonb, $1::text[], $2::text[], $3::text[], $4::text[])::text`, documents, modes, kinds, ids).Scan(&id)
	return id, err
}

func requireSchemaCode(t *testing.T, err error, code string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Fatalf("refusal = %v; want SQLSTATE %s", err, code)
	}
}

func TestTheProtocolOpenLocksAndRecordsItsCompletePlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	tx := schemaTx(t, db)
	id, err := schemaOpen(tx, []string{"z", "a", "z"}, []string{"shared", "shared", "exclusive"}, []string{"block", "artifact", "block", "person"}, []string{"z#x#y", "a", "z#x#y", "alice"})
	if err != nil {
		t.Fatal(err)
	}
	var exclusiveJSON, heldJSON, discovery string
	var protocol int
	var sameXid bool
	if err := tx.QueryRow(ctx, `select current_setting('dispatch.graph_exclusive_documents'), current_setting('dispatch.graph_held_nodes'), discovery, protocol, xid = pg_current_xact_id() from graph_transactions where id = $1::uuid`, id).Scan(&exclusiveJSON, &heldJSON, &discovery, &protocol, &sameXid); err != nil {
		t.Fatal(err)
	}
	var exclusive, held []string
	if err := json.Unmarshal([]byte(exclusiveJSON), &exclusive); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(heldJSON), &held); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(exclusive, []string{"z"}) || !slices.Equal(held, []string{"artifact/a", "block/z#x#y", "person/alice"}) || discovery != "scan" || protocol != 0 || !sameXid {
		t.Fatalf("identity %s: exclusive=%v held=%v discovery=%s protocol=%d same-xid=%v", id, exclusive, held, discovery, protocol, sameXid)
	}
	if _, err := tx.Exec(ctx, `select public.graph_tx_lock_nodes('{block,block}'::text[], '{z#late,z#late}'::text[])`); err != nil {
		t.Fatal(err)
	}
	var heads int
	if err := tx.QueryRow(ctx, `select count(*) from graph_node_heads where locked_xid = pg_current_xact_id()`).Scan(&heads); err != nil || heads != 4 {
		t.Fatalf("held heads=%d: %v; want 4", heads, err)
	}
	if _, err := tx.Exec(ctx, `select public.graph_tx_seal()`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	var positions int
	if err := db.Pool.QueryRow(ctx, `select count(*) from graph_commit_positions`).Scan(&positions); err != nil || positions != 0 {
		t.Fatalf("inert close published %d positions: %v", positions, err)
	}
}

func TestTheProtocolRefusesAnIncompleteOrSealedPlan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, statement, code string
		opened                bool
	}{
		{"no open", `select graph_tx_lock_nodes('{person}'::text[], '{alice}'::text[])`, "GX008", false},
		{"second open", `select graph_tx_open('{"kind":"service","service":"again"}', '{}'::text[], '{}'::text[], '{}'::text[], '{}'::text[])`, "GX002", true},
		// The document of a node not yet held must be held exclusively: shared and absent alike.
		{"undeclared node of a shared document", `select graph_tx_lock_nodes('{block}'::text[], '{d#other}'::text[])`, "GX006", true},
		{"undeclared node of an absent document", `select graph_tx_lock_nodes('{block}'::text[], '{other#b}'::text[])`, "GX006", true},
		{"undeclared node of no document", `select graph_tx_lock_nodes('{person}'::text[], '{alice}'::text[])`, "GX009", true},
		{"sealed lazy lock", `select graph_tx_seal(); select graph_tx_lock_nodes('{block}'::text[], '{d#b}'::text[])`, "GX010", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := storetest.Open(t)
			tx := schemaTx(t, db)
			if tc.opened {
				if _, err := schemaOpen(tx, []string{"d"}, []string{"shared"}, []string{"block"}, []string{"d#b"}); err != nil {
					t.Fatal(err)
				}
			}
			_, err := tx.Exec(context.Background(), tc.statement)
			requireSchemaCode(t, err, tc.code)
		})
	}
}

func TestTheProtocolDerivesADocumentBeforeTakingAnyLock(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"artifact", "block"} {
		for _, documents := range [][]string{{}, {"wrong"}, {"d#x"}} {
			t.Run(fmt.Sprintf("%s/%v", kind, documents), func(t *testing.T) {
				db := storetest.Open(t)
				// The migrated database holds the record of its own graph-writing migrations
				// (20261212100000_stores_moved's identity and heads among them).
				before := protocolRecordOf(t, db)
				tx := schemaTx(t, db)
				id := "d"
				if kind == "block" {
					id = "d#x#y"
				}
				modes := make([]string, len(documents))
				for i := range modes {
					modes[i] = "shared"
				}
				_, err := schemaOpen(tx, documents, modes, []string{kind}, []string{id})
				requireSchemaCode(t, err, "GX006")
				_ = tx.Rollback(context.Background())
				if after := protocolRecordOf(t, db); after != before {
					t.Fatalf("refusal left heads=%d gates=%d identities=%d beside the %+v the migrated database held, then %+v", after.heads-before.heads, after.gates-before.gates, after.identities-before.identities, before, after)
				}
			})
		}
	}
}

// protocolRecord counts and digests the rows of graph_transactions, graph_document_gates,
// graph_node_heads and graph_commit_positions of a database. A migrated database already holds what
// its own graph-writing migrations left - the identity and the node heads of
// 20261212100000_stores_moved among them - so a refusal is held to leaving these rows as they were
// before it: as many, and each unchanged.
type protocolRecord struct {
	identities, gates, heads, positions int
	digest                              string
}

func protocolRecordOf(t *testing.T, db *store.Store) protocolRecord {
	t.Helper()
	var record protocolRecord
	if err := db.Pool.QueryRow(context.Background(), `
		select (select count(*) from graph_transactions), (select count(*) from graph_document_gates),
		       (select count(*) from graph_node_heads), (select count(*) from graph_commit_positions),
		       coalesce((select md5(string_agg(t::text, ',' order by t.id)) from graph_transactions t), '') || ' ' ||
		       coalesce((select md5(string_agg(g::text, ',' order by g.document_id)) from graph_document_gates g), '') || ' ' ||
		       coalesce((select md5(string_agg(h::text, ',' order by h.kind, h.id)) from graph_node_heads h), '') || ' ' ||
		       coalesce((select md5(string_agg(p::text, ',' order by p.commit_position)) from graph_commit_positions p), '')`,
	).Scan(&record.identities, &record.gates, &record.heads, &record.positions, &record.digest); err != nil {
		t.Fatalf("read the graph protocol's record: %v", err)
	}
	return record
}

func TestTheProtocolRefusesASavepointAndRepeatableRead(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := context.Background()
	t.Run("savepoint", func(t *testing.T) {
		tx := schemaTx(t, db)
		nested, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		_, err = schemaOpen(nested, []string{}, []string{}, []string{}, []string{})
		requireSchemaCode(t, err, "GX004")
	})
	t.Run("isolation", func(t *testing.T) {
		tx := schemaTx(t, db)
		if _, err := tx.Exec(ctx, `set transaction isolation level repeatable read`); err != nil {
			t.Fatal(err)
		}
		_, err := schemaOpen(tx, []string{}, []string{}, []string{}, []string{})
		requireSchemaCode(t, err, "GX003")
	})
}

func TestTheInertCloseRefusesEveryEarlyFiring(t *testing.T) {
	t.Parallel()
	for _, constraint := range []string{"all", "graph_transactions_close"} {
		for _, when := range []string{"before open", "between batches", "after last batch"} {
			t.Run(constraint+"/"+when, func(t *testing.T) {
				db := storetest.Open(t)
				ctx := context.Background()
				// The migrated database holds the record of its own graph-writing migrations
				// (20261212100000_stores_moved's identity and heads among them).
				before := protocolRecordOf(t, db)
				tx := schemaTx(t, db)
				fire := "set constraints " + constraint + " immediate"
				if when == "before open" {
					if _, err := tx.Exec(ctx, fire); err != nil {
						t.Fatal(err)
					}
				}
				_, err := schemaOpen(tx, []string{}, []string{}, []string{"person"}, []string{"alice"})
				if when != "before open" {
					if err != nil {
						t.Fatal(err)
					}
					if _, writeErr := tx.Exec(ctx, `insert into graph_nodes (kind,id,supertag,visibility,state,made_at,made_by,source_event) values ('person','alice','person','project','live',now(),'{}',0)`); writeErr != nil {
						t.Fatal(writeErr)
					}
					if when == "after last batch" {
						if _, writeErr := tx.Exec(ctx, `update graph_nodes set attributes='{"last":true}'::jsonb where kind='person' and id='alice'`); writeErr != nil {
							t.Fatal(writeErr)
						}
					}
					_, err = tx.Exec(ctx, fire)
				}
				requireSchemaCode(t, err, "P0001")
				if !strings.Contains(err.Error(), "was closed before its commit") {
					t.Fatal(err)
				}
				_ = tx.Rollback(ctx)
				if after := protocolRecordOf(t, db); after != before {
					t.Fatalf("early close left %+v where the migrated database held %+v", after, before)
				}
			})
		}
	}
	t.Run("no graph identity", func(t *testing.T) {
		tx := schemaTx(t, storetest.Open(t))
		if _, err := tx.Exec(context.Background(), `set constraints all immediate; select graph_tx_seal()`); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(context.Background()); err != nil {
			t.Fatal(err)
		}
	})
}

// A present head must be locked at its sorted place, before the next absent head is inserted.
// A bulk insertion of the earlier absence list makes b visible as an uncommitted conflict while
// this call is still waiting on a; duplicate caller arrays must not produce a conflict either.
func TestDeclaredHeadsLockPresentAndAbsentRowsAtTheirSortedPlace(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	ctx := context.Background()
	if _, err := db.Pool.Exec(ctx, `insert into graph_node_heads (kind,id) values ('person','a')`); err != nil {
		t.Fatal(err)
	}
	holder := schemaTx(t, db)
	if _, err := holder.Exec(ctx, `select 1 from graph_node_heads where kind='person' and id='a' for update`); err != nil {
		t.Fatal(err)
	}
	waiter, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer waiter.Close(ctx)
	done := make(chan error, 1)
	go func() {
		_, err := waiter.Exec(ctx, `select graph_tx_open('{"kind":"service","service":"order"}', '{}'::text[], '{}'::text[], '{person,person,person}'::text[], '{b,a,b}'::text[]); select graph_tx_seal()`)
		done <- err
	}()
	if err, returned := storetest.WaitForQueuedBehind(t, holder, waiter.PgConn().PID(), done); returned {
		t.Fatalf("open returned before its first head queued: %v", err)
	}
	probe := schemaTx(t, db)
	if _, err := probe.Exec(ctx, `set local lock_timeout = '1s'; insert into graph_node_heads (kind,id) values ('person','b')`); err != nil {
		t.Fatalf("later absent head was inserted before the earlier present head locked: %v", err)
	}
	_ = probe.Rollback(ctx)
	_ = holder.Rollback(ctx)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// Gates are taken one at a time in byte order, an absent row created at its own place: the waiter
// declares b before a, so it creates and holds a, then queues on the holder's uncommitted b.
// Whether the holder commits b or rolls it back, the waiter then takes b, and each document has
// one gate row.
func TestGatesAreCreatedAndTakenInByteOrder(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"commit", "rollback"} {
		t.Run(outcome, func(t *testing.T) {
			db := storetest.Open(t)
			ctx := context.Background()
			holder := schemaTx(t, db)
			if _, err := schemaOpen(holder, []string{"b"}, []string{"exclusive"}, []string{}, []string{}); err != nil {
				t.Fatal(err)
			}
			waiter, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
			if err != nil {
				t.Fatal(err)
			}
			defer waiter.Close(ctx)
			done := make(chan error, 1)
			go func() {
				_, err := waiter.Exec(ctx, `select graph_tx_open('{"kind":"service","service":"gates"}', '{b,a}'::text[], '{exclusive,shared}'::text[], '{}'::text[], '{}'::text[]); select graph_tx_seal()`)
				done <- err
			}()
			if err, returned := storetest.WaitForQueuedBehind(t, holder, waiter.PgConn().PID(), done); returned {
				t.Fatalf("open returned before it queued on b: %v", err)
			}
			probe := schemaTx(t, db)
			_, err = probe.Exec(ctx, `set local lock_timeout = '1s'; insert into graph_document_gates (document_id) values ('a')`)
			requireSchemaCode(t, err, "55P03")
			_ = probe.Rollback(ctx)
			if outcome == "commit" {
				if _, err := holder.Exec(ctx, `select graph_tx_seal()`); err != nil {
					t.Fatal(err)
				}
				if err := holder.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			} else {
				_ = holder.Rollback(ctx)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			var a, b int
			if err := db.Pool.QueryRow(ctx, `select count(*) filter (where document_id = 'a'), count(*) filter (where document_id = 'b') from graph_document_gates`).Scan(&a, &b); err != nil || a != 1 || b != 1 {
				t.Fatalf("gate rows a=%d b=%d after the holder's %s: %v", a, b, outcome, err)
			}
		})
	}
}
