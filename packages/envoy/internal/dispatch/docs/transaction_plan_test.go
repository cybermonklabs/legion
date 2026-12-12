package docs

import (
	"context"
	"errors"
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
	held := graphIdentitiesOf(t, db)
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
	var positions, protocol int
	var discovery, serviceName string
	if err := db.Pool.QueryRow(ctx, `select (select count(*) from graph_commit_positions), protocol, discovery, service from graph_transactions where id = $1::uuid`, first).Scan(&positions, &protocol, &discovery, &serviceName); err != nil {
		t.Fatal(err)
	}
	added, kept := held.since(t, db)
	if added != 1 || !kept || positions != 0 || protocol != 0 || discovery != "scan" || serviceName != "ledger-plan-test" {
		return fmt.Errorf("identity metadata: rows=%d beside the %d the migrated database held (kept unchanged: %v) positions=%d protocol=%d discovery=%q service=%q", added, len(held.ids), kept, positions, protocol, discovery, serviceName)
	}
	return nil
}

// graphIdentities is the ids of the graph identities a database holds and the md5 of their rows. A
// migrated database already holds the identities of its own graph-writing migrations
// (20261212100000_stores_moved's among them), so a test counts the identities a write adds beside
// them, and holds those it found to rows unchanged.
type graphIdentities struct {
	ids    []string
	digest string
}

func graphIdentitiesOf(t *testing.T, db *store.Store) graphIdentities {
	t.Helper()
	var held graphIdentities
	if err := db.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(t.id::text order by t.id), '{}'::text[]), coalesce(md5(string_agg(t::text, ',' order by t.id)), '')
		from graph_transactions t`).Scan(&held.ids, &held.digest); err != nil {
		t.Fatal(err)
	}
	return held
}

// since reads how many identities db holds that held did not, and whether the rows held named are
// all there and unchanged.
func (held graphIdentities) since(t *testing.T, db *store.Store) (added int, kept bool) {
	t.Helper()
	if err := db.Pool.QueryRow(context.Background(), `
		select count(*) filter (where not (t.id::text = any(coalesce($1::text[], '{}')))),
		       coalesce(md5(string_agg(t::text, ',' order by t.id) filter (where t.id::text = any(coalesce($1::text[], '{}')))), '') = $2::text
		from graph_transactions t`, held.ids, held.digest).Scan(&added, &kept); err != nil {
		t.Fatal(err)
	}
	return added, kept
}

func TestALedgerRefusesAnInvalidNonzeroGraphWriter(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := storetest.Open(t)
	// The migrated database holds the identities of its own graph-writing migrations
	// (20261212100000_stores_moved's among them), so the write is held to adding none.
	held := graphIdentitiesOf(t, db)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	service := new(Service)
	invalid := store.PersonGraphWriter("", "credential-without-person", "", false)
	_, ledger := service.Join(store.WithGraphWriter(ctx, invalid), tx)
	defer ledger.Discard()
	if err := ledger.Queue(func(b *store.WriteBatch) error {
		b.RegisterGraphNode("person", "never-written")
		b.Queue("", "select 1 / 0")
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if err := ledger.Commit(ctx); !errors.Is(err, store.ErrGraphWriterMissing) {
		t.Fatalf("invalid writer = %v; want ErrGraphWriterMissing rather than a docs fallback", err)
	}
	if added, kept := held.since(t, db); added != 0 || !kept {
		t.Fatalf("invalid writer stored %d identities beside the %d the migrated database held (kept unchanged: %v); want none", added, len(held.ids), kept)
	}
}

func TestABackgroundDocumentIndexRecordsItsServiceWriter(t *testing.T) {
	t.Parallel()
	db, service := blockIndexService(t)
	document := createOwedDocument(t, db, service, "CORE-1", "", "service-writer", nestedSpec("service-writer"), "")
	settle(t, db, document)
	// The foreground fixture is already durable. Only this real background index pass runs
	// after the snapshot; its graph write must not reuse a document author's provenance.
	var before []string
	if err := db.Pool.QueryRow(context.Background(), `select coalesce(array_agg(id::text), '{}'::text[]) from graph_transactions`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	drainBlockIndex(t, service, "service writer")
	var count, protocol int
	var kind, name, discovery string
	if err := db.Pool.QueryRow(context.Background(), `
		select count(*), min(writer_kind), min(service), min(protocol), min(discovery)
		from graph_transactions where id::text <> all($1::text[])
	`, before).Scan(&count, &kind, &name, &protocol, &discovery); err != nil {
		t.Fatal(err)
	}
	if count == 0 || kind != "service" || name != "docs" || protocol != 0 || discovery != "scan" {
		t.Fatalf("background index: rows=%d kind=%q service=%q protocol=%d discovery=%q; want the docs service's protocol-0 scan", count, kind, name, protocol, discovery)
	}
	var other int
	if err := db.Pool.QueryRow(context.Background(), `
		select count(*) from graph_transactions where id::text <> all($1::text[])
		  and (writer_kind <> 'service' or service is distinct from 'docs' or person_id is not null
		       or session_id is not null or session_proven or acting_credential_id is not null)
	`, before).Scan(&other); err != nil || other != 0 {
		t.Fatalf("background index stored %d identities with foreground provenance, %v; want none", other, err)
	}
}
