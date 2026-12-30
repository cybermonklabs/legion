package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestAWritesCommittedCallbackRunsOnceItsRowIsStored catches a callback that runs before the
// commit, or for a write that a before-commit step or its own commit refused.
func TestAWritesCommittedCallbackRunsOnceItsRowIsStored(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	if _, err := database.Pool.Exec(t.Context(), `create table committed_writes (id int unique deferrable initially deferred)`); err != nil {
		t.Fatalf("make the table the writes store in: %v", err)
	}
	const insert = `insert into committed_writes values ($1) returning id`
	inTransaction := func(ctx context.Context, id int) error {
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if err := tx.QueryRow(ctx, insert, id).Scan(new(int)); err != nil {
			return err
		}
		return tx.Commit(ctx)
	}
	for id, row := range []struct {
		name   string
		write  func(context.Context, int) error
		stores bool
	}{
		{name: "a transaction", write: inTransaction, stores: true},
		{name: "a transaction whose before-commit step refuses", write: func(ctx context.Context, id int) error {
			return inTransaction(WithBeforeCommit(ctx, func(context.Context, pgx.Tx) error { return errors.New("refused before commit") }), id)
		}},
		{name: "a single statement", write: func(ctx context.Context, id int) error {
			return database.Pool.WriteQueryRow(ctx, insert, id).Scan(new(int))
		}, stores: true},
		{name: "a single statement whose deferred constraint fails its commit", write: func(ctx context.Context, id int) error {
			return database.Pool.WriteQueryRow(ctx, `insert into committed_writes values ($1), ($1) returning id`, id).Scan(new(int))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			calls := 0
			ctx := WithBeforeWrite(t.Context(), func(context.Context) (func(), error) {
				return func() {
					calls++
					var stored int
					if err := database.Pool.QueryRow(t.Context(), `select count(*) from committed_writes where id = $1`, id).Scan(&stored); err != nil || stored != 1 {
						t.Errorf("the callback found %d stored rows, %v, want the write's one", stored, err)
					}
				}, nil
			})
			err := row.write(ctx, id)
			if (err == nil) != row.stores {
				t.Fatalf("the write answered %v, want stored=%t", err, row.stores)
			}
			want := 0
			if row.stores {
				want = 1
			}
			if calls != want {
				t.Errorf("the callback ran %d times, want %d", calls, want)
			}
		})
	}
}

// TestARequestPoolsWriteIsCheckedBeforeItTakesAConnection catches a way into a request pool, or to its
// system pool, that stores without the check, or that loses the callback of a write it let through.
func TestARequestPoolsWriteIsCheckedBeforeItTakesAConnection(t *testing.T) {
	t.Parallel()
	system, request := openRequestProbe(t)
	viewer := Viewer{Sees: []string{"PUB"}}
	asViewer := WithOwnerRules(WithViewer(t.Context(), viewer), "POST /probe", []OwnerRule{probeRule})
	insert := func(ctx context.Context, tx pgx.Tx, id int, project string) error {
		_, err := tx.Exec(ctx, `insert into rls_probe values ($1, $2)`, id, project)
		return err
	}
	inTransaction := func(options pgx.TxOptions, store func(context.Context, pgx.Tx, int) error) func(context.Context, int) error {
		return func(ctx context.Context, id int) error {
			tx, err := request.BeginTx(ctx, options)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if err := store(ctx, tx, id); err != nil {
				return err
			}
			return tx.Commit(ctx)
		}
	}
	visible := func(ctx context.Context, tx pgx.Tx, id int) error { return insert(ctx, tx, id, "PUB") }
	for index, row := range []struct {
		name  string
		ctx   context.Context
		write func(context.Context, int) error
	}{
		{"a viewer's transaction", asViewer, inTransaction(pgx.TxOptions{}, visible)},
		{"a transaction that stores as the owner", asViewer, inTransaction(pgx.TxOptions{}, func(ctx context.Context, tx pgx.Tx, id int) error {
			return AsOwner(ctx, tx, probeRule, func(tx pgx.Tx) error { return insert(ctx, tx, id, "PRIV") })
		})},
		{"a transaction that finds its viewer in its own snapshot", WithTransactionViewerSource(asViewer,
			func(ctx context.Context, _ pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
				prepared, err := Prepare(viewer)
				return ctx, prepared, err
			}), inTransaction(pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, visible)},
		{"system work given to the request pool", WithSystemWork(t.Context()), inTransaction(pgx.TxOptions{}, visible)},
		{"a viewer's single statement", asViewer, func(ctx context.Context, id int) error {
			return request.WriteQueryRow(ctx, `insert into rls_probe values ($1, 'PUB') returning id`, id).Scan(new(int))
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			id := 100 + index
			stored := func() (rows int) {
				t.Helper()
				if err := system.Pool.QueryRow(t.Context(), `select count(*) from rls_probe where id = $1`, id).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				return rows
			}
			refused := errors.New("the credential ended")
			if err := row.write(WithBeforeWrite(row.ctx, func(context.Context) (func(), error) {
				if held := request.Stat().AcquiredConns() + system.Pool.Stat().AcquiredConns(); held != 0 {
					t.Errorf("the check ran after %d connections were taken, want none", held)
				}
				return nil, refused
			}), id); !errors.Is(err, refused) {
				t.Errorf("the refused write answered %v, want the check's refusal", err)
			}
			if rows := stored(); rows != 0 {
				t.Fatalf("the refused write stored %d rows, want none", rows)
			}
			checks, commits := 0, 0
			if err := row.write(WithBeforeWrite(row.ctx, func(context.Context) (func(), error) {
				checks++
				return func() {
					commits++
					if rows := stored(); rows != 1 {
						t.Errorf("the callback found %d stored rows, want the write's one", rows)
					}
				}, nil
			}), id); err != nil {
				t.Fatal(err)
			}
			if checks != 1 || commits != 1 {
				t.Errorf("the admitted write was checked %d times and confirmed %d times, want once each", checks, commits)
			}
		})
	}
}
