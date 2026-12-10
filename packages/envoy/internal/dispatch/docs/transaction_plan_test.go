package docs

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The real ledger sends its main write phase, an AfterWrites batch and the BeforeCommit step
// under one identity. This test belongs beside the ledger: importing docs into graphstore's
// tests would load refs' read registry and change that package's closed-registry fixture.
func TestLedgerBatchesShareIdentity(t *testing.T) {
	t.Parallel()
	t.Run("one identity", func(t *testing.T) {
		if err := ledgerIdentityProof(t, false); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("independently committed later batch fails the same assertion", func(t *testing.T) {
		if err := ledgerIdentityProof(t, true); err == nil {
			t.Fatal("the identity assertion accepted a later batch on an independent committing transaction")
		}
	})
}

func ledgerIdentityProof(t *testing.T, independent bool) error {
	t.Helper()
	ctx := context.Background()
	db := storetest.Open(t)
	var beforeCommit string
	ctx = store.WithBeforeCommit(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			b.RegisterGraphNode("person", "later")
			b.Queue("", `select current_setting('dispatch.graph_transaction')`).QueryRow(func(row pgx.Row) error { return row.Scan(&beforeCommit) })
			return nil
		})
	})
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	service := new(Service)
	_, ledger := service.Join(store.WithGraphWriter(ctx, store.ServiceGraphWriter("ledger-plan-test")), tx)
	defer ledger.Discard()
	person := func(id string) graphstore.Node {
		return graphstore.PersonNode(id, model.Actor{Kind: "system", ID: "ledger-plan-test"}, time.Now().UTC(), graphstore.NoEvent)
	}
	var first, second string
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		b.RegisterGraphNode("person", "later")
		graphstore.QueueWrite(b, []graphstore.Node{person("first")}, nil)
		b.Queue("", `select current_setting('dispatch.graph_transaction')`).QueryRow(func(row pgx.Row) error { return row.Scan(&first) })
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
		if independent {
			// The fault changes only where the later batch is sent, not the real Ledger.
			// A disjoint node avoids waiting on a head held by the first transaction.
			faultCtx := store.WithoutBeforeCommit(ctx)
			return pgx.BeginFunc(faultCtx, db.Pool, func(other pgx.Tx) error {
				if err := store.EnableGraphTransaction(other, store.ServiceGraphWriter("independent-ledger-batch")); err != nil {
					return err
				}
				return store.RunWrite(faultCtx, other, func(fault *store.WriteBatch) error {
					graphstore.QueueWrite(fault, []graphstore.Node{person("independent")}, nil)
					fault.Queue("", `select current_setting('dispatch.graph_transaction')`).QueryRow(func(row pgx.Row) error { return row.Scan(&second) })
					return nil
				})
			})
		}
		graphstore.QueueWrite(b, []graphstore.Node{person("later")}, nil)
		b.Queue("", `select current_setting('dispatch.graph_transaction')`).QueryRow(func(row pgx.Row) error { return row.Scan(&second) })
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if first == "" || first != second || first != beforeCommit {
		return fmt.Errorf("ledger batches used %q, %q and %q; want one nonempty identity", first, second, beforeCommit)
	}
	var identities, positions, protocol int
	var discovery, serviceName string
	if err := db.Pool.QueryRow(ctx, `select (select count(*) from graph_transactions), (select count(*) from graph_commit_positions), protocol, discovery, service from graph_transactions where id = $1::uuid`, first).Scan(&identities, &positions, &protocol, &discovery, &serviceName); err != nil {
		t.Fatal(err)
	}
	if identities != 1 || positions != 0 || protocol != 0 || discovery != "scan" || serviceName != "ledger-plan-test" {
		return fmt.Errorf("identity metadata: rows=%d positions=%d protocol=%d discovery=%q service=%q", identities, positions, protocol, discovery, serviceName)
	}
	return nil
}
