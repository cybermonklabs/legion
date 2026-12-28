package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

func TestAnOwnerRuleRunsAsTheOwnerAndGivesTheRequestBack(t *testing.T) {
	t.Parallel()
	background := context.Background()
	system, request := openRequestProbe(t)
	ctx := WithOwnerRules(WithViewer(background, Viewer{Sees: []string{"PUB"}}), "POST /probe", []OwnerRule{probeRule})
	begin := func(t *testing.T) pgx.Tx {
		tx, err := request.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(background) })
		return tx
	}
	t.Run("transaction and nested operation restore on callback error", func(t *testing.T) {
		tx := begin(t)
		failure := errors.New("operation refused")
		if err := AsOwner(ctx, tx, probeRule, func(tx pgx.Tx) error {
			if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1, 2, 3}) {
				t.Fatal(got)
			}
			if err := AsOwner(ctx, tx, probeRule, func(pgx.Tx) error { return nil }); err != nil {
				return err
			}
			if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1, 2, 3}) {
				t.Fatal(got)
			}
			return failure
		}); !errors.Is(err, failure) {
			t.Fatal(err)
		}
		if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1}) {
			t.Fatal(got)
		}
	})
	t.Run("savepoint", func(t *testing.T) {
		savepoint, err := begin(t).Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := AsOwner(ctx, savepoint, probeRule, func(tx pgx.Tx) error {
			if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1, 2, 3}) {
				t.Fatal(got)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if got := readProbe(t, ctx, savepoint); !slices.Equal(got, []int{1}) {
			t.Fatal(got)
		}
	})
	t.Run("failed SQL rolls back", func(t *testing.T) {
		tx := begin(t)
		err := AsOwner(ctx, tx, probeRule, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, `select 1/0`); return err })
		var failed *pgconn.PgError
		if !errors.As(err, &failed) || failed.Code != "22012" {
			t.Errorf("AsOwner answered %v, want the statement's own error", err)
		}
		if err := tx.QueryRow(ctx, `select 1`).Scan(new(int)); !errors.Is(err, pgx.ErrTxClosed) {
			t.Fatalf("failed owner operation left transaction open: %v", err)
		}
	})
	t.Run("owner read restores after rows close", func(t *testing.T) {
		tx := begin(t)
		if err := AsOwnerIn(ctx, tx, probeRule, func(q Queryer) error {
			if got := readProbe(t, ctx, q); !slices.Equal(got, []int{1, 2, 3}) {
				t.Fatal(got)
			}
			if err := q.QueryRow(ctx, `select id from rls_probe where id = $1`, 99).Scan(new(int)); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatal(err)
			}
			return AsOwnerIn(ctx, q, probeRule, func(q Queryer) error {
				if got := readProbe(t, ctx, q); !slices.Equal(got, []int{1, 2, 3}) {
					t.Errorf("the rule inside the rule read %v, want every row", got)
				}
				return nil
			})
		}); err != nil {
			t.Fatal(err)
		}
		if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1}) {
			t.Fatal(got)
		}
	})
	t.Run("owner read failure rolls back", func(t *testing.T) {
		tx := begin(t)
		if err := AsOwnerIn(ctx, tx, probeRule, func(q Queryer) error { return q.QueryRow(ctx, `select 1/0`).Scan(new(int)) }); err == nil {
			t.Fatal("read succeeded")
		}
		if err := tx.QueryRow(ctx, `select 1`).Scan(new(int)); !errors.Is(err, pgx.ErrTxClosed) {
			t.Fatal(err)
		}
	})
	t.Run("pool owner read", func(t *testing.T) {
		if err := AsOwnerIn(ctx, request, probeRule, func(q Queryer) error {
			if got := readProbe(t, ctx, q); !slices.Equal(got, []int{1, 2, 3}) {
				t.Fatal(got)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if got := readProbe(t, ctx, request); !slices.Equal(got, []int{1}) {
			t.Fatal(got)
		}
	})
	t.Run("a read queued as the owner leaves the rest of its batch to the request", func(t *testing.T) {
		tx := begin(t)
		var before, owned, after []int
		into := func(ids *[]int) func(pgx.Row) error { return func(row pgx.Row) error { return row.Scan(ids) } }
		batch := &pgx.Batch{}
		batch.Queue(probeRows).QueryRow(into(&before))
		if err := QueueReadAsOwner(ctx, tx, batch, probeRule, func(b *pgx.Batch) { b.Queue(probeRows).QueryRow(into(&owned)) }); err != nil {
			t.Fatal(err)
		}
		batch.Queue(probeRows).QueryRow(into(&after))
		if err := tx.SendBatch(ctx, batch).Close(); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(before, []int{1}) || !slices.Equal(owned, []int{1, 2, 3}) || !slices.Equal(after, []int{1}) {
			t.Fatalf("the batch read %v, then %v as the owner, then %v", before, owned, after)
		}
	})
	t.Run("a read queued on a transaction of the owner switches no role", func(t *testing.T) {
		tx, err := system.Pool.Begin(background)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(background) }()
		batch := &pgx.Batch{}
		if err := QueueReadAsOwner(background, tx, batch, probeRule, func(b *pgx.Batch) { b.Queue(probeRows) }); err != nil || batch.Len() != 1 {
			t.Fatalf("queued %d statements (%v), want the read alone", batch.Len(), err)
		}
	})
	t.Run("write phase restores before ordinary SQL", func(t *testing.T) {
		tx := begin(t)
		var after []int
		if err := RunWrite(ctx, tx, func(b *WriteBatch) error {
			QueueAsOwner(b, probeRule, func(b *WriteBatch) {
				b.Queue("", `insert into rls_probe values (10, 'PRIV')`)
				QueueAsOwner(b, probeRule, func(b *WriteBatch) { b.Queue("", `insert into rls_probe values (11, 'PRIV')`) })
			})
			b.Queue("", probeRows).QueryRow(func(row pgx.Row) error { return row.Scan(&after) })
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if !slices.Equal(after, []int{1}) {
			t.Fatal(after)
		}
		if err := RunWrite(ctx, tx, func(b *WriteBatch) error { b.Queue("", `insert into rls_probe values (12, 'PRIV')`); return nil }); !refusedByPolicy(err) {
			t.Fatal(err)
		}
	})
	t.Run("declared lock-only operation keeps caller writes under policy", func(t *testing.T) {
		tx := begin(t)
		var role string
		var after []int
		if err := RunWrite(ctx, tx, func(b *WriteBatch) error {
			b.RequireOwnerRule(probeRule)
			b.Queue("", `insert into rls_probe values (13, 'PUB')`)
			b.Queue("", `select current_user::text`).QueryRow(func(row pgx.Row) error { return row.Scan(&role) })
			b.Queue("", probeRows).QueryRow(func(row pgx.Row) error { return row.Scan(&after) })
			return nil
		}); err != nil {
			t.Fatal(err)
		}
		if role != RequestRole || !slices.Equal(after, []int{1, 13}) {
			t.Fatalf("declared lock-only batch used role %q and read %v, want %s and [1 13]", role, after, RequestRole)
		}
		undeclared := WithOwnerRules(ctx, "POST /undeclared-lock", nil)
		if err := RunWrite(undeclared, tx, func(b *WriteBatch) error {
			b.RequireOwnerRule(probeRule)
			b.Queue("", `insert into rls_probe values (14, 'PUB')`)
			return nil
		}); !errors.Is(err, ErrOwnerRuleNotDeclared) {
			t.Fatalf("undeclared lock-only batch returned %v", err)
		}
		if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1, 13}) {
			t.Fatalf("undeclared lock-only batch wrote rows: %v", got)
		}
		if err := RunWrite(ctx, tx, func(b *WriteBatch) error {
			b.RequireOwnerRule(probeRule)
			b.Queue("", `insert into rls_probe values (15, 'PRIV')`)
			return nil
		}); !refusedByPolicy(err) {
			t.Fatalf("declared lock-only batch bypassed caller policy: %v", err)
		}
	})
	t.Run("undeclared operation sends no batch", func(t *testing.T) {
		undeclared := WithOwnerRules(ctx, "GET /probe", nil)
		tx := begin(t)
		if err := AsOwner(undeclared, tx, probeRule, func(pgx.Tx) error { t.Error("undeclared callback ran"); return nil }); !errors.Is(err, ErrOwnerRuleNotDeclared) || !strings.Contains(err.Error(), "GET /probe") {
			t.Fatal(err)
		}
		batch := &pgx.Batch{}
		if err := QueueReadAsOwner(undeclared, tx, batch, probeRule, func(*pgx.Batch) { t.Error("undeclared callback ran") }); !errors.Is(err, ErrOwnerRuleNotDeclared) || batch.Len() != 0 {
			t.Errorf("QueueReadAsOwner answered %v and queued %d statements, want ErrOwnerRuleNotDeclared and none", err, batch.Len())
		}
		if err := AsOwnerIn(undeclared, request, probeRule, func(Queryer) error { t.Error("undeclared callback ran"); return nil }); !errors.Is(err, ErrOwnerRuleNotDeclared) {
			t.Errorf("AsOwnerIn answered %v, want ErrOwnerRuleNotDeclared", err)
		}
		if err := RequireOwnerRule(undeclared, probeRule); !errors.Is(err, ErrOwnerRuleNotDeclared) {
			t.Fatal(err)
		}
		if err := RunWrite(undeclared, tx, func(b *WriteBatch) error {
			b.Queue("", `insert into rls_probe values (30, 'PUB')`)
			QueueAsOwner(b, probeRule, func(b *WriteBatch) { b.Queue("", `insert into rls_probe values (31, 'PRIV')`) })
			return nil
		}); !errors.Is(err, ErrOwnerRuleNotDeclared) {
			t.Fatal(err)
		}
		if got := readProbe(t, ctx, tx); slices.Contains(got, 30) {
			t.Fatal("partial undeclared batch ran")
		}
	})
	t.Run("system write phase keeps system role", func(t *testing.T) {
		if err := pgx.BeginFunc(background, system.Pool, func(tx pgx.Tx) error {
			if err := RunWrite(background, tx, func(b *WriteBatch) error {
				QueueAsOwner(b, probeRule, func(b *WriteBatch) { b.Queue("", `insert into rls_probe values (20, 'PRIV')`) })
				return nil
			}); err != nil {
				return err
			}
			var role string
			if err := tx.QueryRow(background, `select current_user::text`).Scan(&role); err != nil {
				return err
			}
			if role == RequestRole {
				t.Fatal("system transaction became request role")
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	})
}

type ownerCountingReader struct {
	Queryer
	count *int
}

func (q ownerCountingReader) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	*q.count++
	return q.Queryer.Query(ctx, sql, args...)
}

func (q ownerCountingReader) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	*q.count++
	return q.Queryer.QueryRow(ctx, sql, args...)
}

type ownerCountingTx struct {
	pgx.Tx
	count *int
}

func (q ownerCountingTx) WithOwnerReads(ctx context.Context, rule OwnerRule, fn func(Queryer) error) error {
	return AsOwnerIn(ctx, q.Tx, rule, func(authorized Queryer) error {
		return fn(ownerCountingReader{Queryer: authorized, count: q.count})
	})
}

func TestOwnerReadProviderPreservesTransactionDecorator(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, request := openRequestProbe(t)
	ctx = WithOwnerRules(WithViewer(ctx, Viewer{Sees: []string{"PUB"}}), "GET /decorated", []OwnerRule{probeRule})
	tx, err := request.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	count := 0
	decorated := ownerCountingTx{Tx: tx, count: &count}
	if err := AsOwnerIn(ctx, decorated, probeRule, func(q Queryer) error {
		if got := readProbe(t, ctx, q); !slices.Equal(got, []int{1, 2, 3}) {
			t.Fatal(got)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("decorated owner read count=%d, want 1", count)
	}
	if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1}) {
		t.Fatal(got)
	}
}
