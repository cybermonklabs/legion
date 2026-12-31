package asof_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const pastIssues = "select key from issues order by key"

func seedPastIssues(t *testing.T, database *store.Store) {
	t.Helper()
	for _, seed := range []string{
		`insert into projects (key, name, default_assignee, visibility)
			values ('PUB', 'Public', 'alice@example.com', 'public'), ('PRIV', 'Private', 'alice@example.com', 'private')`,
		`insert into issues (key, project_key, number, title, created_by, rank, created_at) values
			('PUB-1', 'PUB', 1, 'Visible', '{"kind":"user","id":"alice"}', '00000001', '2026-11-01T00:00:00Z'),
			('PRIV-1', 'PRIV', 1, 'Hidden', '{"kind":"user","id":"alice"}', '00000002', '2026-11-01T00:00:00Z'),
			('PUB-2', 'PUB', 2, 'Later', '{"kind":"user","id":"alice"}', '00000003', '2026-11-20T00:00:00Z')`,
		`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
			select key, 1, 'issue.created', created_by, jsonb_build_object('title', title, 'status', status, 'rank', rank), false, created_at
			from issues`,
	} {
		if _, err := database.Pool.Exec(t.Context(), seed); err != nil {
			t.Fatal(err)
		}
	}
}

func oneTripIssues(send func(*pgx.Batch) pgx.BatchResults) ([]string, error) {
	var keys []string
	batch := &pgx.Batch{}
	batch.Queue(pastIssues).Query(func(rows pgx.Rows) error {
		var err error
		keys, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	})
	err := send(batch).Close()
	return keys, err
}

func inOneTripOf(pool *store.Pool, options pgx.TxOptions) func(context.Context) ([]string, error) {
	return func(ctx context.Context) ([]string, error) {
		tx, err := pool.BeginTx(ctx, options)
		if err != nil {
			return nil, err
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		return oneTripIssues(func(batch *pgx.Batch) pgx.BatchResults { return pool.SendTxBatchInOneTrip(ctx, tx, batch) })
	}
}

// PUB-1 and PRIV-1 stand at the cut, and PUB-2 came after it. An outsider sees no private issue at the
// cut with or without a viewer on its connection, since the request role starts with no project, so the
// row of the named member is the one that fails where a read at a cut loses its reader.
func TestARequestReadsThePastAsItsReader(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPastIssues(t, database)
	request := storetest.Request(t, database).Pool
	past := asof.WithCut(t.Context(), mustCut(t, "2026-11-10T00:00:00Z"))
	as := func(sees ...string) context.Context {
		return store.WithViewer(past, store.Viewer{Person: "reader@example.com", Sees: sees})
	}
	keys := func(rows pgx.Rows, err error) ([]string, error) {
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	}
	inTransaction := func(options pgx.TxOptions) func(context.Context) ([]string, error) {
		return func(ctx context.Context) ([]string, error) {
			tx, err := request.BeginTx(ctx, options)
			if err != nil {
				return nil, err
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			return keys(tx.Query(ctx, pastIssues))
		}
	}
	every := []string{"PRIV-1", "PUB-1"}
	for who, reader := range map[string]struct {
		ctx  context.Context
		want []string
	}{
		"an outsider":           {as("PUB"), []string{"PUB-1"}},
		"a named member":        {as("PRIV", "PUB"), every},
		"the server's own work": {store.WithSystemWork(past), every},
	} {
		for way, read := range map[string]func(context.Context) ([]string, error){
			"Query": func(ctx context.Context) ([]string, error) { return keys(request.Query(ctx, pastIssues)) },
			"QueryRow": func(ctx context.Context) (found []string, err error) {
				err = request.QueryRow(ctx, "select array_agg(key order by key) from issues").Scan(&found)
				return found, err
			},
			"SendBatch": func(ctx context.Context) ([]string, error) {
				batch := &pgx.Batch{}
				batch.Queue(pastIssues)
				results := request.SendBatch(ctx, batch)
				defer results.Close()
				return keys(results.Query())
			},
			"SendBatchInOneTrip": func(ctx context.Context) ([]string, error) {
				return oneTripIssues(func(batch *pgx.Batch) pgx.BatchResults { return request.SendBatchInOneTrip(ctx, batch) })
			},
			"a transaction":                                       inTransaction(pgx.TxOptions{}),
			"a transaction with one snapshot":                     inTransaction(pgx.TxOptions{IsoLevel: pgx.RepeatableRead}),
			"a one-trip batch in a transaction":                   inOneTripOf(request, pgx.TxOptions{}),
			"a one-trip batch in a transaction with one snapshot": inOneTripOf(request, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}),
		} {
			if got, err := read(reader.ctx); err != nil || !slices.Equal(got, reader.want) {
				t.Errorf("%s reads %v at the cut by %s (%v), want %v", who, got, way, err, reader.want)
			}
		}
		if tag, err := request.Exec(reader.ctx, pastIssues); err != nil || tag.RowsAffected() != int64(len(reader.want)) {
			t.Errorf("%s reads %d issues at the cut by Exec (%v), want %d", who, tag.RowsAffected(), err, len(reader.want))
		}
	}
	if _, err := request.Query(past, pastIssues); !errors.Is(err, store.ErrNoViewer) {
		t.Errorf("a read at the cut with no reader: %v, want %v", err, store.ErrNoViewer)
	}
}

// PUB-9 has no issue. The policy shows a reader an absent issue and a hidden one alike, so the shadow keeps such a
// key only where nothing is hidden from the reader.
func TestALinkAtACutNamesNoBlockerThatItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPastIssues(t, database)
	if _, err := database.Pool.Exec(t.Context(), `insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select issue_key, 2, 'issue.updated', actor, payload || '{"blocked_by": ["PRIV-1", "PUB-2", "PUB-9"]}', false, '2026-11-02T00:00:00Z'
		from events where issue_key = 'PUB-1'`); err != nil {
		t.Fatal(err)
	}
	request := storetest.Request(t, database).Pool
	past := asof.WithCut(t.Context(), mustCut(t, "2026-11-10T00:00:00Z"))
	every := []string{"PRIV-1", "PUB-2", "PUB-9"}
	read := func(who string, ctx context.Context, want []string) {
		t.Helper()
		var got []string
		if err := request.QueryRow(ctx, `select array_agg(target_key order by target_key) from issue_links where issue_key = 'PUB-1'`).
			Scan(&got); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s reads the blockers %v at the cut (%v), want %v", who, got, err, want)
		}
	}
	outsider := store.WithViewer(past, store.Viewer{Person: "reader@example.com", Sees: []string{"PUB"}, Open: true})
	read("an outsider", outsider, []string{"PUB-2"})
	read("a limited member", store.WithViewer(past, store.Viewer{Person: "limited@example.com", Sees: []string{"PUB"}}), []string{"PUB-2"})
	read("a member", store.WithViewer(past, store.Viewer{Person: "member@example.com", Sees: []string{"PRIV", "PUB"}, Open: true}), every)
	read("the server's own work", store.WithSystemWork(past), every)
	if _, err := database.Pool.Exec(t.Context(), `update projects set visibility = 'public'`); err != nil {
		t.Fatal(err)
	}
	read("the outsider with everything public", outsider, every)
}

// The store finds the role and the reader of a request's transaction inside the transaction that the
// decorator wrapped.
func TestATransactionAtACutKeepsItsReaderAndItsOwnerReads(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPastIssues(t, database)
	request := storetest.Request(t, database).Pool
	type resolvedKey struct{}
	ctx := store.WithOwnerRules(asof.WithCut(t.Context(), mustCut(t, "2026-11-10T00:00:00Z")), "GET /past", []store.OwnerRule{store.OwnerReadsAccess})
	ctx = store.WithViewer(ctx, store.Viewer{Sees: []string{"PUB"}})
	read := func(what string, q store.Queryer, want ...string) {
		t.Helper()
		var got []string
		if err := q.QueryRow(ctx, "select array_agg(key order by key) from issues").Scan(&got); err != nil || !slices.Equal(got, want) {
			t.Errorf("%s reads %v (%v), want %v", what, got, err, want)
		}
	}
	asOwner := func(what string, q store.Queryer) {
		t.Helper()
		if err := store.AsOwnerIn(ctx, q, store.OwnerReadsAccess, func(q store.Queryer) error {
			read(what, q, "PRIV-1", "PUB-1")
			return nil
		}); err != nil {
			t.Errorf("%s: %v", what, err)
		}
	}
	asOwner("a declared owner read on the pool", request)
	read("the pool after an owner read", request, "PUB-1")

	resolving := store.WithTransactionViewerSource(ctx, func(ctx context.Context, tx pgx.Tx, options pgx.TxOptions) (context.Context, *store.PreparedViewer, error) {
		if options.AccessMode != pgx.ReadOnly {
			t.Errorf("a transaction at the cut opens %q, want it read-only", options.AccessMode)
		}
		viewer, err := store.Prepare(store.Viewer{Sees: []string{"PRIV"}, Person: "fresh@example.com"})
		return context.WithValue(ctx, resolvedKey{}, "resolved"), viewer, err
	})
	tx, err := request.BeginTx(resolving, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	read("the transaction's own reader", tx, "PRIV-1")
	asOwner("a declared owner read in the transaction", tx)
	read("the transaction after an owner read", tx, "PRIV-1")
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for what, tx := range map[string]pgx.Tx{"the transaction": tx, "its savepoint": savepoint} {
		if carried := store.TransactionContext(tx); carried == nil || carried.Value(resolvedKey{}) != "resolved" {
			t.Errorf("%s lost the context of its reader: %v", what, carried)
		}
	}
	if err := store.SetViewer(ctx, savepoint, store.Viewer{Sees: []string{"PUB"}}); err != nil {
		t.Fatal(err)
	}
	read("the savepoint with another reader", savepoint, "PUB-1")
}

func TestAOneTripBatchIsHeldToItsRequestsReaderAndRules(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedPastIssues(t, database)
	request := storetest.Request(t, database).Pool
	present := store.WithOwnerRules(t.Context(), "GET /batched", nil)
	for _, when := range []struct {
		name             string
		ctx              context.Context
		outsider, member []string
	}{
		{"now", present, []string{"PUB-1", "PUB-2"}, []string{"PRIV-1", "PUB-1", "PUB-2"}},
		{"at a cut", asof.WithCut(present, mustCut(t, "2026-11-10T00:00:00Z")), []string{"PUB-1"}, []string{"PRIV-1", "PUB-1"}},
	} {
		for way, send := range map[string]func(context.Context, *pgx.Batch) error{
			"on the pool": func(ctx context.Context, batch *pgx.Batch) error {
				return request.SendBatchInOneTrip(ctx, batch).Close()
			},
			"in a transaction": func(ctx context.Context, batch *pgx.Batch) error {
				return pgx.BeginTxFunc(ctx, request, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(tx pgx.Tx) error {
					return request.SendTxBatchInOneTrip(ctx, tx, batch).Close()
				})
			},
		} {
			for who, reader := range map[string]struct{ sees, want []string }{
				"an outsider": {[]string{"PUB"}, when.outsider}, "a named member": {[]string{"PRIV", "PUB"}, when.member},
			} {
				ctx := store.WithViewer(when.ctx, store.Viewer{Person: "reader@example.com", Sees: reader.sees})
				got, err := oneTripIssues(func(batch *pgx.Batch) pgx.BatchResults { return closedWith(send(ctx, batch)) })
				if err != nil || !slices.Equal(got, reader.want) {
					t.Errorf("%s reads %v %s by a batch %s (%v), want %v", who, got, when.name, way, err, reader.want)
				}
			}
			ctx := store.WithViewer(when.ctx, store.Viewer{Sees: []string{"PUB"}})
			undeclared := &pgx.Batch{}
			undeclared.Queue(pastIssues)
			undeclared.Queue("select key from issues where false and exists (select from dispatch_issue_inherited_values(array['PUB-1'], null))")
			if err := send(ctx, undeclared); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
				t.Errorf("a batch %s %s with a statement of an undeclared owner rule: %v, want %v", way, when.name, err, store.ErrOwnerRuleNotDeclared)
			}
		}
		ctx := store.WithViewer(when.ctx, store.Viewer{Sees: []string{"PUB"}})
		tx, err := request.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		batch := &pgx.Batch{}
		batch.Queue(pastIssues)
		if err := request.SendTxBatchInOneTrip(ctx, savepoint, batch).Close(); err == nil || !strings.Contains(err.Error(), "sends no one-trip batch") {
			t.Errorf("a batch in a savepoint %s: %v, want the refusal of a transaction that the pool did not open", when.name, err)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
}

type closedBatch struct {
	pgx.BatchResults
	err error
}

func closedWith(err error) pgx.BatchResults { return closedBatch{err: err} }

func (c closedBatch) Close() error { return c.err }
