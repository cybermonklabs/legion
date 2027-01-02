//go:build testhooks

package store

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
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
		"begin locked, whose lock the owner takes before the reader's statement": func(*testing.T) (pgx.Tx, error) {
			return request.BeginLocked(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}, StatementTimeoutSetting(time.Minute), probeRule, probeLock)
		},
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
	t.Run("a connection that breaks after a refused operation", func(t *testing.T) {
		tx, err := request.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(background) }()
		refused := errors.New("operation refused")
		err = AsOwner(ctx, tx, probeRule, func(tx pgx.Tx) error {
			var ended bool
			if err := system.Pool.QueryRow(background, `select pg_terminate_backend($1, 10000)`, int32(BackendPID(tx))).Scan(&ended); err != nil || !ended {
				t.Fatalf("the transaction's connection did not end: %v", err)
			}
			return refused
		})
		if err == nil || errors.Is(err, refused) || !strings.Contains(err.Error(), "give the transaction its role back") || !strings.Contains(err.Error(), refused.Error()) {
			t.Errorf("AsOwner answered %v, want the lost role, with the operation's refusal as text alone", err)
		}
	})
	t.Run("a read of the pool under a rule that is not declared", func(t *testing.T) {
		undeclared := WithOwnerRules(ctx, "GET /probe", nil)
		if err := AsOwnerIn(undeclared, request, probeRule, func(Queryer) error { t.Error("undeclared callback ran"); return nil }); !errors.Is(err, ErrOwnerRuleNotDeclared) {
			t.Errorf("AsOwnerIn answered %v, want ErrOwnerRuleNotDeclared", err)
		}
		if _, err := request.BeginLocked(undeclared, pgx.TxOptions{}, "", probeRule, probeLock); !errors.Is(err, ErrOwnerRuleNotDeclared) {
			t.Errorf("BeginLocked answered %v, want ErrOwnerRuleNotDeclared", err)
		}
	})
	t.Run("a begin locked by a text that is not one lock", func(t *testing.T) {
		for _, text := range []string{probeRows, probeLock + "; " + probeRows} {
			if tx, err := request.BeginLocked(ctx, pgx.TxOptions{}, "", probeRule, text); err == nil {
				_ = tx.Rollback(background)
				t.Errorf("BeginLocked began with %q, want it refused", text)
			}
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
			if IsRequestRole(role) {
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
		err := AsOwner(ctx, tx, probeRule, func(tx pgx.Tx) error { _, err := tx.Exec(ctx, `select 1/0`); return err })
		if !ReadSQLState(err).Is(pgerrcode.DivisionByZero) {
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
	t.Run("a message as the owner that fails leaves no owner behind", func(t *testing.T) {
		refused := errors.New("row refused")
		refuse := func(pgx.Row) error { return refused }
		readOwnerBatch := func(tx pgx.Tx, queue func(*LockBatch)) error {
			batch := &LockBatch{}
			if err := batch.QueueReadAsOwner(ctx, tx, probeRule, func(*pgx.Batch) { queue(batch) }); err != nil {
				return err
			}
			return SendBatch(ctx, tx, batch)
		}
		writeOwnerBatch := func(tx pgx.Tx, queue func(*WriteBatch)) error {
			return RunWrite(ctx, tx, func(b *WriteBatch) error {
				QueueAsOwner(b, probeRule, queue)
				return nil
			})
		}
		fails := func(err error) bool { return ReadSQLState(err).Is(pgerrcode.DivisionByZero) }
		refuses := func(err error) bool { return errors.Is(err, refused) }
		for name, row := range map[string]struct {
			send func(pgx.Tx) error
			want func(error) bool
		}{
			"a write phase with a failing statement": {func(tx pgx.Tx) error {
				return writeOwnerBatch(tx, func(b *WriteBatch) { b.Queue("", `select 1/0`) })
			}, fails},
			"a write phase with a refused row": {func(tx pgx.Tx) error {
				return writeOwnerBatch(tx, func(b *WriteBatch) { b.Queue("", `select 1`).QueryRow(refuse) })
			}, refuses},
			"a batch of locks with a failing statement": {func(tx pgx.Tx) error {
				return readOwnerBatch(tx, func(b *LockBatch) { b.Queue(`select 1/0`) })
			}, fails},
			"a batch of locks with a refused row": {func(tx pgx.Tx) error {
				return readOwnerBatch(tx, func(b *LockBatch) { b.Queue(`select 1`).QueryRow(refuse) })
			}, refuses},
		} {
			tx := begin(t)
			var before, after string
			if err := tx.QueryRow(ctx, `select current_user`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			if err := row.send(tx); !row.want(err) {
				t.Errorf("%s answered %v, want its own error", name, err)
			}
			if err := tx.QueryRow(ctx, `select current_user`).Scan(&after); err == nil && after != before {
				t.Errorf("after %s the transaction goes on as %s, want %s or its end", name, after, before)
			}
			_ = tx.Rollback(ctx)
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
