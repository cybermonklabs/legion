package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

// The first pending tail reaches a second trigger relation, whose tail reaches a third.
// Neither later relation is locked at entry to the commit path. All three groups must finish
// before the seal, and no already-immediate group needs another SET CONSTRAINTS.
func TestDeferredFlushReachesNewTriggerRelationsBeforeSealing(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"commit", "prepare"} {
		for _, opening := range []string{"body", "BeforeCommit"} {
			t.Run(operation+"/"+opening, func(t *testing.T) {
				db := openTestStore(t)
				ctx := testwait.Context(t)
				groups := []deferredTestGroup{
					{"chain_first", "tail_first", "pending_first"},
					{"chain_second", "tail_second", "pending_second"},
					{"chain_third", "tail_third", "pending_third"},
				}
				installDeferredTestGroups(t, db, groups)
				if _, err := db.Pool.Exec(ctx, `
					create function flush_test.reach_next() returns trigger language plpgsql as $$
					begin
						execute format('insert into %I.%I values ($1,true,false,true), ($1,false,false,true)', tg_argv[0], tg_argv[1])
							using tg_argv[2];
						return null;
					end $$;
				`); err != nil {
					t.Fatal(err)
				}
				for i, g := range groups[:2] {
					next := groups[i+1]
					if _, err := db.Pool.Exec(ctx, "create constraint trigger reach_next after insert on "+g.table()+
						" deferrable initially deferred for each row when (new.asserted and new.relevant)"+
						" execute function flush_test.reach_next("+QuoteLiteral(next.schema)+", "+QuoteLiteral(next.relation)+", "+QuoteLiteral(next.node())+")"); err != nil {
						t.Fatal(err)
					}
				}
				var secondOID, thirdOID uint32
				if err := db.Pool.QueryRow(ctx, `select $1::regclass::oid, $2::regclass::oid`, groups[1].table(), groups[2].table()).Scan(&secondOID, &thirdOID); err != nil {
					t.Fatal(err)
				}
				before := readDeferredPublication(t, ctx, db)
				var identity, xid string
				open := func(ctx context.Context, tx pgx.Tx) error {
					if err := openDeferredTestPlan(ctx, tx, groups, false, false); err != nil {
						return err
					}
					if err := queueDeferredTestRows(ctx, tx, groups[0], false); err != nil {
						return err
					}
					return tx.QueryRow(ctx, `select current_setting('dispatch.graph_transaction'), pg_current_xact_id()::text`).Scan(&identity, &xid)
				}
				if opening == "BeforeCommit" {
					ctx = WithBeforeCommit(ctx, open)
				}
				tx, probe := beginDeferredTestTransaction(t, ctx, db, "", groups)
				pid := int32(tx.Conn().PgConn().PID())
				if opening == "body" {
					if err := open(ctx, tx); err != nil {
						t.Fatal(err)
					}
				}
				var held int
				if err := tx.QueryRow(ctx, `select count(*) from pg_locks
					where pid = pg_backend_pid() and locktype = 'relation' and granted
					and database = (select oid from pg_database where datname = current_database())
					and relation = any($1::oid[])`, []uint32{secondOID, thirdOID}).Scan(&held); err != nil {
					t.Fatal(err)
				}
				if held != 0 {
					t.Fatalf("cascading-tail fixture already holds %d locks on its later trigger relations", held)
				}
				for _, g := range groups[:2] {
					probe.groups = append(probe.groups, pgx.Identifier{g.schema, "reach_next"}.Sanitize())
				}
				probe.beforeSeal = func(ctx context.Context, driver pgx.Tx) error {
					var err error
					probe.effects, err = readDeferredTestEffects(ctx, driver)
					return err
				}
				endErr := finishDeferredTestTransaction(ctx, db, tx, operation)
				if err := deferredTestReceipt(probe, groups, identity, xid, pid, endErr); err != nil {
					t.Fatal(err)
				}
				requireDeferredTestEffects(t, ctx, db, 6)
				if got := readDeferredPublication(t, ctx, db); got != before {
					t.Fatalf("cascading tails published through the inert close: before=%+v after=%+v", before, got)
				}
			})
		}
	}
}

func TestDeferredFlushDiscoveryFailureRollsBackBeforeSealing(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := openTestStore(t)
	group := deferredTestGroup{"tail_feature", "pending_tail", "pending"}
	installDeferredTestGroups(t, db, []deferredTestGroup{group})
	before := readDeferredPublication(t, ctx, db)
	tx, probe := beginDeferredTestTransaction(t, ctx, db, "", []deferredTestGroup{group})
	refusal := &pgconn.PgError{Code: "GX010", Message: "graph transaction is sealed"}
	probe.Tx = deferredDiscoveryFailureTx{Tx: probe.Tx, refusal: refusal}
	if err := openDeferredTestPlan(ctx, tx, []deferredTestGroup{group}, true, false); err != nil {
		t.Fatal(err)
	}
	conn := tx.Conn()
	err := tx.Commit(ctx)
	var pgErr *pgconn.PgError
	if !errors.Is(err, ErrGraphTransactionSealed) || !errors.As(err, &pgErr) || pgErr != refusal {
		t.Fatalf("catalog discovery lost its named or inspectable refusal: %v", err)
	}
	if probe.sealSeen || conn.PgConn().TxStatus() != 'I' {
		t.Fatalf("catalog discovery failure sealed=%v transaction status=%c; want an unsealed rollback", probe.sealSeen, conn.PgConn().TxStatus())
	}
	requireDeferredTestEffects(t, ctx, db, 0)
	var remaining int
	if err := db.Pool.QueryRow(ctx, `select
		(select count(*) from graph_transactions where service = 'deferred-flush-test') +
		(select count(*) from graph_node_heads where id = 'flush-open' or id like 'tail-node-%') +
		(select count(*) from tail_feature.pending) +
		(select count(*) from priority_tuples where from_id = 'absent-tail-member')`).Scan(&remaining); err != nil {
		t.Fatal(err)
	}
	if remaining != 0 {
		t.Fatalf("catalog discovery failure left %d identity, head, source or priority rows", remaining)
	}
	if got := readDeferredPublication(t, ctx, db); got != before {
		t.Fatalf("catalog discovery failure published graph state: before=%+v after=%+v", before, got)
	}
}

type deferredDiscoveryFailureTx struct {
	pgx.Tx
	refusal error
}

func (t deferredDiscoveryFailureTx) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "pg_catalog.pg_constraint") {
		return nil, t.refusal
	}
	return t.Tx.Query(ctx, sql, args...)
}
