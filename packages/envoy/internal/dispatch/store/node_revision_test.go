package store_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A graph transaction's commit tail records its identity and the time on the head of every node
// it changed, in the same database transaction, so graphstore.NodeRevision moves with each
// committed change of the node and with nothing else: a node whose graph_nodes row the transaction
// wrote, or from which it appended a tuple, takes the transaction as its revision; a node it held
// without changing, a rolled-back change and a node no graph transaction changed keep theirs.
// It lives in store's external tests so INFRA-1098's c-one-write-path command, which builds
// store and api, runs it.
func TestASealKeepsTheHeadOfEveryNodeItChanged(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := store.OpenLatestMigratedTestStore(t)
	revisions := revisionReader(t, db)
	first := revisionTransaction(t, db, true, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{revisionPerson("kept"), revisionPerson("revised")}, nil)
	})
	if got := revisions("kept", "revised"); got[0] != first || got[1] != first {
		t.Fatalf("the revisions after the transaction that made both nodes = %q; want %s for both", got, first)
	}
	rowed := revisionTransaction(t, db, true, func(tx pgx.Tx) error {
		return holdPeople(ctx, tx, []string{"kept", "revised"}, rowVersion("revised"))
	})
	if got := revisions("kept", "revised"); got[0] != first || got[1] != rowed {
		t.Fatalf("after a row version of revised alone, with kept held = %q; want kept at %s and revised at %s", got, first, rowed)
	}
	revisionTransaction(t, db, false, func(tx pgx.Tx) error {
		return holdPeople(ctx, tx, []string{"kept"}, rowVersion("kept"))
	})
	if got := revisions("kept"); got[0] != first {
		t.Fatalf("kept's revision after a rolled-back change = %q; want %s", got[0], first)
	}
	appended := revisionTransaction(t, db, true, func(tx pgx.Tx) error {
		if err := holdPeople(ctx, tx, []string{"kept", "revised"}); err != nil {
			return err
		}
		// The legacy writer appends after the graph transaction captured its sequence floor.
		if err := pgx.BeginFunc(ctx, db.Pool, func(legacy pgx.Tx) error {
			return holdPeople(ctx, legacy, nil, tupleFrom("revised"))
		}); err != nil {
			return err
		}
		return holdPeople(ctx, tx, nil, tupleFrom("kept"))
	})
	if got := revisions("kept", "revised"); got[0] != appended || got[1] != rowed {
		t.Fatalf("after concurrent tuple appends = %q; want kept at %s and revised at %s", got, appended, rowed)
	}
	if got := revisions("never"); got[0] != "" {
		t.Errorf("a node no graph transaction changed has revision %q; want none", got[0])
	}
	var ordered bool
	if err := db.Pool.QueryRow(ctx, `select coalesce(max(last_changed_at) filter (where id = 'revised') < max(last_changed_at) filter (where id = 'kept'), false)
		from graph_node_heads where kind = 'person' and id in ('kept', 'revised')`).Scan(&ordered); err != nil || !ordered {
		t.Errorf("revised's last_changed_at before kept's = %t, %v; want true", ordered, err)
	}
}

// A head's last_changed_at is the time the change's commit tail ran, after the head was taken,
// so a transaction that began before another but changes the node after the other committed
// stamps the later time, not its own start.
func TestALaterChangeStampsALaterTime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	db := store.OpenLatestMigratedTestStore(t)
	revisionTransaction(t, db, true, func(tx pgx.Tx) error {
		return graphstore.Write(ctx, tx, []graphstore.Node{revisionPerson("stamped")}, nil)
	})
	stamp := func() time.Time {
		t.Helper()
		var at time.Time
		if err := db.Pool.QueryRow(ctx, `select last_changed_at from graph_node_heads where kind = 'person' and id = 'stamped'`).Scan(&at); err != nil {
			t.Fatal(err)
		}
		return at
	}
	early, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer early.Rollback(ctx)
	if _, err := early.Exec(ctx, "select 1"); err != nil {
		t.Fatal(err)
	}
	revisionTransaction(t, db, true, func(tx pgx.Tx) error {
		return holdPeople(ctx, tx, []string{"stamped"}, rowVersion("stamped"))
	})
	between := stamp()
	if err := store.EnableGraphTransaction(early, store.ServiceGraphWriter("node-revision-test")); err != nil {
		t.Fatal(err)
	}
	if err := holdPeople(ctx, early, []string{"stamped"}, rowVersion("stamped")); err != nil {
		t.Fatal(err)
	}
	if err := early.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if last := stamp(); !last.After(between) {
		t.Fatalf("the change committed last stamped %s, not after the change committed before it at %s", last, between)
	}
}

// revisionPerson is a person node for the revision tests.
func revisionPerson(login string) graphstore.Node {
	return graphstore.PersonNode(login, model.Actor{Kind: "system", ID: "node-revision-test"}, time.Now().UTC(), graphstore.NoEvent)
}

// revisionReader answers the person nodes' revisions (graphstore.NodeRevision), in order.
func revisionReader(t *testing.T, db *store.Store) func(logins ...string) []string {
	return func(logins ...string) []string {
		t.Helper()
		revisions := make([]string, len(logins))
		for index, login := range logins {
			revision, err := graphstore.NodeRevision(context.Background(), db.Pool, graphstore.KindPerson, login)
			if err != nil {
				t.Fatal(err)
			}
			revisions[index] = revision
		}
		return revisions
	}
}

// revisionTransaction runs write in one graph transaction of a service writer, commits it where
// commit says so and rolls it back otherwise, and answers its identity.
func revisionTransaction(t *testing.T, db *store.Store, commit bool, write func(tx pgx.Tx) error) string {
	t.Helper()
	ctx := context.Background()
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if err := store.EnableGraphTransaction(tx, store.ServiceGraphWriter("node-revision-test")); err != nil {
		t.Fatal(err)
	}
	if err := write(tx); err != nil {
		t.Fatal(err)
	}
	var identity string
	if err := tx.QueryRow(ctx, `select id::text from graph_transactions where xid = pg_current_xact_id()`).Scan(&identity); err != nil {
		t.Fatal(err)
	}
	if commit {
		if err := tx.Commit(ctx); err != nil {
			t.Fatal(err)
		}
	}
	return identity
}

// revisionChange queues one change of a held person node on a batch.
type revisionChange func(b *store.WriteBatch)

// holdPeople sends one batch that holds every login's person node and makes the changes.
func holdPeople(ctx context.Context, tx pgx.Tx, logins []string, changes ...revisionChange) error {
	return store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		for _, login := range logins {
			b.RegisterGraphNode(graphstore.KindPerson, login)
		}
		b.Queue("", "select 1")
		for _, change := range changes {
			change(b)
		}
		return nil
	})
}

// rowVersion writes a new version of the person node's graph_nodes row, with the same values.
func rowVersion(login string) revisionChange {
	return func(b *store.WriteBatch) {
		b.Queue("", "update graph_nodes set source_event = source_event where kind = $1 and id = $2", graphstore.KindPerson, login)
	}
}

// tupleFrom appends a value tuple from the person node.
func tupleFrom(login string) revisionChange {
	return func(b *store.WriteBatch) {
		b.Queue("", `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ($1, $2, 'node_revision_test', 'value', 'changed', now(), '{}'::jsonb, 0, true)`, graphstore.KindPerson, login)
	}
}
