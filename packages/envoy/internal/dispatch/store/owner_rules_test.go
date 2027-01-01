package store

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
)

func TestAnOwnerRuleRunsAsTheOwnerAndGivesTheRequestBack(t *testing.T) {
	t.Parallel()
	background := context.Background()
	system, request := openRequestProbe(t)
	ctx := WithOwnerRules(WithViewer(background, Viewer{Sees: []string{"PUB"}}), "POST /probe", []ownerrule.Rule{probeRule})
	for name, open := range map[string]func(*testing.T) (pgx.Tx, error){
		"begin": func(*testing.T) (pgx.Tx, error) { return request.Begin(ctx) },
		"begin in turn": func(*testing.T) (pgx.Tx, error) {
			return request.BeginInTurn(ctx, lockEach(IssueOwner("TRN-1")))
		},
		"begin in turn, whose opening reads as the owner and runs twice": func(t *testing.T) (pgx.Tx, error) {
			holder, err := system.Pool.BeginInTurn(background, lockEach(IssueOwner("TRN-1")))
			if err != nil {
				return nil, err
			}
			defer func() { _ = holder.Rollback(background) }()
			var owned, own [][]int
			tx, err := request.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
				if err := AsOwnerIn(ctx, tx, probeRule, func(q Queryer) error {
					owned = append(owned, readProbe(t, ctx, q))
					return nil
				}); err != nil {
					return err
				}
				own = append(own, readProbe(t, ctx, tx))
				err := LockOwner(ctx, tx, IssueOwner("TRN-1"))
				_ = holder.Rollback(background)
				return err
			})
			if all, seen := [][]int{{1, 2, 3}, {1, 2, 3}}, [][]int{{1}, {1}}; err == nil && !(reflect.DeepEqual(owned, all) && reflect.DeepEqual(own, seen)) {
				t.Errorf("the openings read %v as the owner and %v as the request, want %v and %v", owned, own, all, seen)
			}
			return tx, err
		},
	} {
		t.Run(name, func(t *testing.T) {
			requireOwnerRules(t, ctx, func(t *testing.T) pgx.Tx {
				tx, err := open(t)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = tx.Rollback(background) })
				return tx
			})
		})
	}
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

func requireOwnerRules(t *testing.T, ctx context.Context, begin func(*testing.T) pgx.Tx) {
	t.Helper()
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
		if err := AsOwner(ctx, tx, probeRule, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, `select 1/0`); return err }); err == nil {
			t.Fatal("operation succeeded")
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
			if err := q.QueryRow(ctx, `select id from rls_probe where id = 99`).Scan(new(int)); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatal(err)
			}
			return nil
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
	t.Run("undeclared operation sends no batch", func(t *testing.T) {
		undeclared := WithOwnerRules(ctx, "GET /probe", nil)
		tx := begin(t)
		if err := AsOwner(undeclared, tx, probeRule, func(pgx.Tx) error { t.Error("undeclared callback ran"); return nil }); !errors.Is(err, ErrOwnerRuleNotDeclared) || !strings.Contains(err.Error(), "GET /probe") {
			t.Fatal(err)
		}
		if err := checkOwnerRule(undeclared, probeRule); !errors.Is(err, ErrOwnerRuleNotDeclared) {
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

func (q ownerCountingTx) WithOwnerReads(ctx context.Context, rule ownerrule.Rule, fn func(Queryer) error) error {
	return AsOwnerIn(ctx, q.Tx, rule, func(authorized Queryer) error {
		return fn(ownerCountingReader{Queryer: authorized, count: q.count})
	})
}

func TestOwnerReadProviderPreservesTransactionDecorator(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, request := openRequestProbe(t)
	ctx = WithOwnerRules(WithViewer(ctx, Viewer{Sees: []string{"PUB"}}), "GET /decorated", []ownerrule.Rule{probeRule})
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
