package graphstore_test

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func planTx(t *testing.T, db *store.Store) pgx.Tx {
	t.Helper()
	tx, err := db.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if err := store.EnableGraphTransaction(tx, store.ServiceGraphWriter("transaction-plan-test")); err != nil {
		t.Fatal(err)
	}
	return tx
}

func sendPlan(t *testing.T, tx pgx.Tx, register func(*store.WriteBatch)) {
	t.Helper()
	batch := store.NewWriteBatch(context.Background())
	register(&batch)
	batch.Queue("", "select 1")
	if err := batch.Send(context.Background(), tx); err != nil {
		t.Fatal(err)
	}
}

func planPerson(id string) graphstore.Node {
	return graphstore.PersonNode(id, model.Actor{Kind: "system", ID: "transaction-plan-test"}, time.Now().UTC(), graphstore.NoEvent)
}

func requirePlanCode(t *testing.T, err error, code string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Fatalf("error = %v; want SQLSTATE %s", err, code)
	}
}

// The waiter lists b before a. It must create and hold a before waiting for the holder's
// uncommitted b. The third transaction proves that fact by queuing behind a, not by a sleep.
func TestDocumentGateCreationCannotInvertOrder(t *testing.T) {
	t.Parallel()
	for _, outcome := range []string{"commit", "rollback"} {
		t.Run(outcome, func(t *testing.T) {
			ctx := context.Background()
			db := storetest.Open(t)
			holder := planTx(t, db)
			sendPlan(t, holder, func(b *store.WriteBatch) { b.RegisterGraphDocument("b", true) })
			waiter := planTx(t, db)
			waiterPID := waiter.Conn().PgConn().PID()
			batch := store.NewWriteBatch(ctx)
			batch.RegisterGraphDocument("b", true)
			batch.RegisterGraphDocument("a", false)
			batch.RegisterGraphNode("person", "after-gates")
			batch.Queue("", "select 1")
			done := make(chan error, 1)
			go func() {
				if err := batch.Send(ctx, waiter); err != nil {
					done <- err
					return
				}
				done <- waiter.Commit(ctx)
			}()
			if err, returned := storetest.WaitForQueuedBehind(t, holder, waiterPID, done); returned {
				t.Fatalf("waiter returned before queuing on b: %v", err)
			}
			// The declared head must still be untouched while the open waits at its gate.
			headProbe := planTx(t, db)
			headPID := headProbe.Conn().PgConn().PID()
			headDone := make(chan error, 1)
			go func() {
				_, err := headProbe.Exec(ctx, `insert into graph_node_heads (kind,id) values ('person','after-gates')`)
				headDone <- err
			}()
			if err, returned := storetest.WaitForQueuedBehind(t, holder, headPID, headDone); !returned || err != nil {
				t.Fatalf("a node head was taken before all gates: returned=%t error=%v", returned, err)
			}
			_ = headProbe.Rollback(ctx)
			probe := planTx(t, db)
			probePID := probe.Conn().PgConn().PID()
			probeCtx, cancel := context.WithCancel(ctx)
			defer cancel()
			probed := make(chan error, 1)
			go func() {
				_, err := probe.Exec(probeCtx, `insert into graph_document_gates (document_id) values ('a')`)
				probed <- err
			}()
			if err, returned := storetest.WaitForQueuedBehind(t, holder, probePID, probed); returned {
				t.Fatalf("a was not held before the waiter queued on b: %v", err)
			}
			cancel()
			if err := <-probed; err == nil {
				t.Fatal("cancelled a probe that was not waiting")
			}
			_ = probe.Rollback(ctx)
			if outcome == "commit" {
				if err := holder.Commit(ctx); err != nil {
					t.Fatal(err)
				}
			} else if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			var gates int
			if err := db.Pool.QueryRow(ctx, `select count(*) from graph_document_gates where document_id in ('a','b')`).Scan(&gates); err != nil || gates != 2 {
				t.Fatalf("gates = %d, %v; want two distinct gate rows", gates, err)
			}
		})
	}
}

func TestGateModesNeverUpgrade(t *testing.T) {
	t.Parallel()
	for _, exclusive := range []bool{false, true} {
		t.Run(fmt.Sprintf("exclusive=%t", exclusive), func(t *testing.T) {
			ctx := context.Background()
			db := storetest.Open(t)
			// An already committed gate distinguishes its row-lock mode from the insert's wait.
			if _, err := db.Pool.Exec(ctx, `insert into graph_document_gates (document_id) values ('d')`); err != nil {
				t.Fatal(err)
			}
			holder := planTx(t, db)
			sendPlan(t, holder, func(b *store.WriteBatch) {
				b.RegisterGraphDocument("d", false)
				b.RegisterGraphDocument("d", exclusive)
			})
			waiter := planTx(t, db)
			pid := waiter.Conn().PgConn().PID()
			batch := store.NewWriteBatch(ctx)
			batch.RegisterGraphDocument("d", false)
			batch.Queue("", "select 1")
			done := make(chan error, 1)
			go func() { done <- batch.Send(ctx, waiter) }()
			err, returned := storetest.WaitForQueuedBehind(t, holder, pid, done)
			if exclusive {
				if returned {
					t.Fatalf("strongest declared mode did not exclude a shared holder: %v", err)
				}
			} else {
				if !returned || err != nil {
					t.Fatalf("shared plans serialized: returned=%t error=%v", returned, err)
				}
				upgrade := store.NewWriteBatch(ctx)
				upgrade.RegisterGraphDocument("d", true)
				upgrade.Queue("", "select 1 / 0")
				if err := upgrade.Send(ctx, holder); !errors.Is(err, store.ErrGraphPlanExpanded) {
					t.Fatalf("gate upgrade = %v; want ErrGraphPlanExpanded before SQL", err)
				}
			}
			_ = holder.Rollback(ctx)
			if !returned {
				if err := <-done; err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestLaterBatchCannotExpandSharedPlan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		register func(*store.WriteBatch)
	}{
		{"new document", func(b *store.WriteBatch) { b.RegisterGraphDocument("other", false) }},
		{"stronger mode", func(b *store.WriteBatch) { b.RegisterGraphDocument("d", true) }},
		{"shared document node", func(b *store.WriteBatch) { b.RegisterGraphNode("block", "d#late") }},
		{"document-free node", func(b *store.WriteBatch) { b.RegisterGraphNode("person", "late") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			tx := planTx(t, storetest.Open(t))
			sendPlan(t, tx, func(b *store.WriteBatch) { b.RegisterGraphNode("block", "d#declared") })
			batch := store.NewWriteBatch(ctx)
			tc.register(&batch)
			batch.Queue("", "select 1 / 0")
			err := batch.Send(ctx, tx)
			var refusal *store.GraphPlanError
			if !errors.Is(err, store.ErrGraphPlanExpanded) || !errors.As(err, &refusal) {
				t.Fatalf("later batch = %v; want the named plan refusal before SQL", err)
			}
			if tx.Conn().PgConn().TxStatus() != 'T' {
				t.Fatal("refused batch reached PostgreSQL")
			}
		})
	}
	t.Run("exclusive document admits lazy nodes and reuses held nodes", func(t *testing.T) {
		tx := planTx(t, storetest.Open(t))
		sendPlan(t, tx, func(b *store.WriteBatch) {
			b.RegisterGraphDocument("d", true)
			b.RegisterGraphNode("person", "declared")
		})
		sendPlan(t, tx, func(b *store.WriteBatch) {
			b.RegisterGraphNode("block", "d#late#embedded")
			b.RegisterGraphNode("person", "declared")
		})
		sendPlan(t, tx, func(b *store.WriteBatch) { b.RegisterGraphNode("block", "d#late#embedded") })
		var heads int
		if err := tx.QueryRow(context.Background(), `select count(*) from graph_node_heads where locked_xid = pg_current_xact_id()`).Scan(&heads); err != nil || heads != 2 {
			t.Fatalf("held heads = %d, %v; want two", heads, err)
		}
	})
}

func TestGraphWriteInSavepointIsRefused(t *testing.T) {
	t.Parallel()
	for _, opened := range []bool{false, true} {
		t.Run(fmt.Sprintf("opened=%t", opened), func(t *testing.T) {
			ctx := context.Background()
			db := storetest.Open(t)
			top := planTx(t, db)
			if opened {
				sendPlan(t, top, func(b *store.WriteBatch) { b.RegisterGraphNode("person", "nested") })
			}
			nested, err := top.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer nested.Rollback(ctx)
			if err := graphstore.Write(ctx, nested, []graphstore.Node{planPerson("nested")}, nil); !errors.Is(err, store.ErrGraphWriteInSavepoint) {
				t.Fatalf("savepoint write = %v; want ErrGraphWriteInSavepoint", err)
			}
			var nodes int
			if err := nested.QueryRow(ctx, `select count(*) from graph_nodes where kind='person' and id='nested'`).Scan(&nodes); err != nil || nodes != 0 {
				t.Fatalf("savepoint stored %d nodes: %v", nodes, err)
			}
		})
	}
}

func TestAGraphOpenRefusesAForeignOrSavepointTransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	// The migrated database holds the identities of its own graph-writing migrations
	// (20261212100000_stores_moved's among them), so the refusals are held to adding none.
	before := planTableRecord(t, db, "graph_transactions")
	conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	foreign, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer foreign.Rollback(ctx)
	if err := store.EnableGraphTransaction(foreign, store.ServiceGraphWriter("foreign")); !errors.Is(err, store.ErrGraphForeignTransaction) {
		t.Fatalf("foreign open = %v; want ErrGraphForeignTransaction", err)
	}
	if err := graphstore.Write(ctx, foreign, []graphstore.Node{planPerson("foreign")}, nil); !errors.Is(err, store.ErrGraphForeignTransaction) {
		t.Fatalf("foreign graph batch = %v; want ErrGraphForeignTransaction", err)
	}
	top := planTx(t, db)
	nested, err := top.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer nested.Rollback(ctx)
	if err := store.EnableGraphTransaction(nested, store.ServiceGraphWriter("nested")); !errors.Is(err, store.ErrGraphWriteInSavepoint) {
		t.Fatalf("savepoint open = %v; want ErrGraphWriteInSavepoint", err)
	}
	if after := planTableRecord(t, db, "graph_transactions"); after != before {
		t.Fatalf("refused opens left graph_transactions at %s; the migrated database held %s", after, before)
	}
}

func TestABatchAfterTheSealIsRefused(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	tx := planTx(t, storetest.Open(t))
	if err := graphstore.Write(ctx, tx, []graphstore.Node{planPerson("sealed")}, nil); err != nil {
		t.Fatal(err)
	}
	// This test alone seals outside the commit path to exercise the database-state refusal,
	// rather than merely sending on a closed pgx transaction after Commit returned.
	if _, err := tx.Exec(ctx, `select public.graph_tx_seal()`); err != nil {
		t.Fatal(err)
	}
	err := graphstore.Write(ctx, tx, []graphstore.Node{planPerson("sealed")}, nil)
	if !errors.Is(err, store.ErrGraphTransactionSealed) {
		t.Fatalf("batch after seal = %v; want ErrGraphTransactionSealed", err)
	}
	requirePlanCode(t, err, "GX010")
}

// Every early-close arm compares all affected tables with its own pre-transaction counts.
// Seed tuples and nodes are part of that baseline; none is deleted to make the assertion pass.
func TestAnEarlyCloseRefusesTheTransaction(t *testing.T) {
	t.Parallel()
	for _, constraint := range []string{"all", "graph_transactions_close"} {
		for _, when := range []string{"before open", "between batches", "after last batch"} {
			t.Run(constraint+"/"+when, func(t *testing.T) {
				ctx := context.Background()
				db := storetest.Open(t)
				before := planTableCounts(t, db)
				tx := planTx(t, db)
				fire := "set constraints " + constraint + " immediate"
				if when == "before open" {
					if _, err := tx.Exec(ctx, fire); err != nil {
						t.Fatal(err)
					}
				}
				err := graphstore.Write(ctx, tx, []graphstore.Node{planPerson("early-close")}, nil)
				if when != "before open" {
					if err != nil {
						t.Fatal(err)
					}
					if when == "after last batch" {
						if err := graphstore.Write(ctx, tx, nil, []graphstore.Tuple{{FromKind: "person", FromID: "early-close", Kind: "test", ToKind: "value", ToID: "last", At: time.Now().UTC(), Who: model.Actor{Kind: "system", ID: "transaction-plan-test"}, Asserted: true}}); err != nil {
							t.Fatal(err)
						}
					}
					_, err = tx.Exec(ctx, fire)
				}
				if !errors.Is(err, store.ErrGraphClosedEarly) {
					t.Fatalf("early firing = %v; want ErrGraphClosedEarly", err)
				}
				requirePlanCode(t, err, "P0001")
				if when == "between batches" {
					// The second real batch must not turn the already-refused transaction
					// into a success, nor replace the close's original error above.
					if err := graphstore.Write(ctx, tx, []graphstore.Node{planPerson("early-close")}, nil); err == nil {
						t.Fatal("a batch after the early close succeeded")
					}
				}
				if err := tx.Commit(ctx); err == nil {
					t.Fatal("early-close transaction committed")
				}
				_ = tx.Rollback(ctx)
				if after := planTableCounts(t, db); !reflect.DeepEqual(after, before) {
					t.Fatalf("early close changed table counts: before=%v after=%v", before, after)
				}
			})
		}
	}
	t.Run("no graph open preserves immediate constraints", func(t *testing.T) {
		ctx := context.Background()
		db := storetest.Open(t)
		if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `set constraints all immediate; select 1`)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func planTableCounts(t *testing.T, db *store.Store) map[string]int64 {
	t.Helper()
	counts := make(map[string]int64)
	for _, table := range []string{"graph_transactions", "graph_document_gates", "graph_node_heads", "graph_nodes", "graph_tuples", "graph_commit_positions", "graph_tuple_transactions", "graph_relation_heads", "graph_value_heads", "graph_transaction_events", "events"} {
		var count int64
		if err := db.Pool.QueryRow(context.Background(), "select count(*) from "+table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		counts[table] = count
	}
	return counts
}

// planTableRecord reads a table's row count and the md5 of its rows. A migrated database already
// holds the record its own graph-writing migrations left - the identity and the node heads of
// 20261212100000_stores_moved among them - so a refusal is held to the rows it found, as many and
// each unchanged, rather than to none.
func planTableRecord(t *testing.T, db *store.Store, table string) string {
	t.Helper()
	var record string
	if err := db.Pool.QueryRow(context.Background(), "select count(*) || ' rows, md5 ' || coalesce(md5(string_agg(r::text, ',' order by r::text)), '') from "+table+" r").Scan(&record); err != nil {
		t.Fatalf("read %s: %v", table, err)
	}
	return record
}

func TestAnOpenRefusesADocumentNodeWithoutItsDocument(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"artifact", "block"} {
		for _, documents := range [][]string{{}, {"wrong"}, {"d#x"}} {
			t.Run(fmt.Sprintf("%s/%v", kind, documents), func(t *testing.T) {
				ctx := context.Background()
				db := storetest.Open(t)
				// The migrated database holds the record of its own graph-writing migrations
				// (20261212100000_stores_moved's identity and heads among them).
				locks := []string{"graph_document_gates", "graph_node_heads", "graph_transactions"}
				before := make(map[string]string, len(locks))
				for _, table := range locks {
					before[table] = planTableRecord(t, db, table)
				}
				tx := planTx(t, db)
				id := "d"
				if kind == "block" {
					id = "d#x#embedded"
				}
				modes := make([]string, len(documents))
				for index := range modes {
					modes[index] = "shared"
				}
				var identity string
				err := tx.QueryRow(ctx, `select public.graph_tx_open('{"kind":"service","service":"missing-document-test"}', $1::text[], $2::text[], $3::text[], $4::text[])::text`, documents, modes, []string{kind}, []string{id}).Scan(&identity)
				requirePlanCode(t, err, "GX006")
				_ = tx.Rollback(ctx)
				for _, table := range locks {
					if after := planTableRecord(t, db, table); after != before[table] {
						t.Fatalf("refused open left %s at %s; the migrated database held %s", table, after, before[table])
					}
				}
			})
		}
	}
	for _, mode := range []string{"shared", "exclusive"} {
		for _, kind := range []string{"artifact", "block"} {
			for _, document := range []string{"d", "wrong"} {
				t.Run("lazy/"+mode+"/"+kind+"/"+document, func(t *testing.T) {
					ctx := context.Background()
					tx := planTx(t, storetest.Open(t))
					sendPlan(t, tx, func(b *store.WriteBatch) {
						b.RegisterGraphDocument("d", mode == "exclusive")
						b.RegisterGraphNode("block", "d#declared#embedded")
					})
					// A held node remains reusable under a shared gate too.
					if _, err := tx.Exec(ctx, `select graph_tx_lock_nodes('{block}'::text[], '{d#declared#embedded}'::text[])`); err != nil {
						t.Fatal(err)
					}
					id := document
					if kind == "block" {
						id += "#x#embedded"
					}
					_, err := tx.Exec(ctx, `select graph_tx_lock_nodes($1::text[], $2::text[])`, []string{kind}, []string{id})
					if mode == "exclusive" && document == "d" {
						if err != nil {
							t.Fatal(err)
						}
					} else {
						requirePlanCode(t, err, "GX006")
					}
				})
			}
		}
	}
}
