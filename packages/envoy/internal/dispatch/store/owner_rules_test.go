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
	t.Run("merge reports", func(t *testing.T) {
		viewed := WithViewer(background, Viewer{Sees: []string{"PUB"}})
		begin := func(t *testing.T, ctx context.Context, options pgx.TxOptions) pgx.Tx {
			t.Helper()
			tx, err := request.BeginTx(ctx, options)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = tx.Rollback(background) })
			return tx
		}
		assertRefused := func(t *testing.T, err error, route string) {
			t.Helper()
			if !errors.Is(err, ErrOwnerRuleNotDeclared) || !strings.Contains(err.Error(), route) || !strings.Contains(err.Error(), string(OwnerReadsMergeReports)) {
				t.Fatalf("merge-report owner operation was not refused for %s: %v", route, err)
			}
		}
		assertNoWrites := func(t *testing.T) {
			t.Helper()
			var count int
			if err := system.Pool.QueryRow(background, `select count(*) from rls_probe where id between 40 and 51`).Scan(&count); err != nil || count != 0 {
				t.Fatalf("merge-report writes=%d, want 0: %v", count, err)
			}
		}
		readOnly := pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}
		for _, route := range []string{
			"GET /api/v2/merge-window/decisions",
			"GET /api/v1/merge-window/repos/{owner}/{name}/tail",
		} {
			t.Run(route, func(t *testing.T) {
				declared := WithOwnerRules(viewed, route, []OwnerRule{OwnerReadsMergeReports})
				t.Run("reads in the snapshot and restores the request role", func(t *testing.T) {
					tx := begin(t, declared, readOnly)
					if got := readProbe(t, declared, tx); !slices.Equal(got, []int{1}) {
						t.Fatal(got)
					}
					var beforePID int
					var beforeSnapshot string
					var beforeRole string
					if err := tx.QueryRow(declared, `select pg_backend_pid(), txid_current_snapshot()::text, current_user::text`).Scan(&beforePID, &beforeSnapshot, &beforeRole); err != nil {
						t.Fatal(err)
					}
					if !IsRequestRole(beforeRole) {
						t.Fatalf("snapshot began as %q, want a request role", beforeRole)
					}
					count := 0
					decorated := ownerCountingTx{Tx: tx, count: &count}
					if err := AsOwnerIn(declared, decorated, OwnerReadsMergeReports, func(q Queryer) error {
						if got := readProbe(t, declared, q); !slices.Equal(got, []int{1, 2, 3}) {
							t.Fatal(got)
						}
						var role, isolation, readOnly, snapshot string
						var pid int
						if err := q.QueryRow(declared, `select current_user::text, current_setting('transaction_isolation'), current_setting('transaction_read_only'), pg_backend_pid(), txid_current_snapshot()::text`).Scan(&role, &isolation, &readOnly, &pid, &snapshot); err != nil {
							return err
						}
						if IsRequestRole(role) || isolation != "repeatable read" || readOnly != "on" || pid != beforePID || snapshot != beforeSnapshot {
							t.Fatalf("owner role=%q isolation=%q readOnly=%q pid=%d snapshot=%q; request pid=%d snapshot=%q", role, isolation, readOnly, pid, snapshot, beforePID, beforeSnapshot)
						}
						return nil
					}); err != nil {
						t.Fatal(err)
					}
					if count != 2 {
						t.Fatalf("decorated merge-report reads=%d, want 2", count)
					}
					var role string
					if err := tx.QueryRow(declared, `select current_user::text`).Scan(&role); err != nil || role != beforeRole {
						t.Fatalf("restored role=%q, want %q: %v", role, beforeRole, err)
					}
					if got := readProbe(t, declared, tx); !slices.Equal(got, []int{1}) {
						t.Fatal(got)
					}
				})
				t.Run("omitting the rule refuses before a query", func(t *testing.T) {
					omitted := WithOwnerRules(viewed, route, nil)
					tx := begin(t, omitted, readOnly)
					err := AsOwnerIn(omitted, tx, OwnerReadsMergeReports, func(q Queryer) error {
						t.Error("undeclared merge-report callback ran")
						return q.QueryRow(omitted, `select 1/0`).Scan(new(int))
					})
					assertRefused(t, err, route)
					if got := readProbe(t, omitted, tx); !slices.Equal(got, []int{1}) {
						t.Fatal(got)
					}
				})
				t.Run("write-capable operations refuse before SQL", func(t *testing.T) {
					tx := begin(t, declared, pgx.TxOptions{})
					err := AsOwner(declared, tx, OwnerReadsMergeReports, func(tx pgx.Tx) error {
						t.Error("write-capable merge-report callback ran")
						_, err := tx.Exec(declared, `insert into rls_probe values (40, 'PRIV')`)
						return err
					})
					assertRefused(t, err, route)
					batch := &pgx.Batch{}
					err = QueueReadAsOwner(declared, tx, batch, OwnerReadsMergeReports, func(b *pgx.Batch) {
						t.Error("raw-batch merge-report callback ran")
						b.Queue(`insert into rls_probe values (45, 'PRIV')`)
					})
					assertRefused(t, err, route)
					if batch.Len() != 0 {
						t.Fatalf("read-only merge-report operation queued %d raw-batch statements, want none", batch.Len())
					}
					err = RunWrite(declared, tx, func(b *WriteBatch) error {
						b.Queue("", `insert into rls_probe values (41, 'PUB')`)
						QueueAsOwner(b, OwnerReadsMergeReports, func(b *WriteBatch) {
							b.Queue("", `insert into rls_probe values (42, 'PRIV')`)
						})
						return nil
					})
					assertRefused(t, err, route)
					if got := readProbe(t, declared, tx); !slices.Equal(got, []int{1}) {
						t.Fatal(got)
					}
					if err := tx.Rollback(background); err != nil {
						t.Fatal(err)
					}
					assertNoWrites(t)
				})
				t.Run("pool reads cannot escape the snapshot", func(t *testing.T) {
					for _, q := range []Queryer{request, system.Pool, ownerStatements{pool: request}} {
						err := AsOwnerIn(declared, q, OwnerReadsMergeReports, func(q Queryer) error {
							t.Error("pool merge-report callback ran")
							return q.QueryRow(declared, `insert into rls_probe values (43, 'PRIV') returning id`).Scan(new(int))
						})
						assertRefused(t, err, route)
					}
					assertNoWrites(t)
				})
				t.Run("a write through the reader rolls back the read-only snapshot", func(t *testing.T) {
					tx := begin(t, declared, readOnly)
					err := AsOwnerIn(declared, tx, OwnerReadsMergeReports, func(q Queryer) error {
						return q.QueryRow(declared, `insert into rls_probe values (44, 'PRIV') returning id`).Scan(new(int))
					})
					var refused *pgconn.PgError
					if !errors.As(err, &refused) || refused.Code != "25006" {
						t.Fatalf("write through read-only owner reader: %v", err)
					}
					if err := tx.QueryRow(declared, `select 1`).Scan(new(int)); !errors.Is(err, pgx.ErrTxClosed) {
						t.Fatalf("failed owner read left transaction open: %v", err)
					}
					assertNoWrites(t)
				})
			})
		}
		for _, route := range []string{
			"GET /api/v2/merge-bot/shadow",
			"POST /api/v2/merge-window/decisions",
		} {
			t.Run("a third route cannot invoke the declared rule/"+route, func(t *testing.T) {
				declared := WithOwnerRules(viewed, route, []OwnerRule{OwnerReadsMergeReports})
				tx := begin(t, declared, readOnly)
				err := AsOwnerIn(declared, tx, OwnerReadsMergeReports, func(q Queryer) error {
					t.Error("third-route merge-report callback ran")
					return q.QueryRow(declared, `select 1/0`).Scan(new(int))
				})
				assertRefused(t, err, route)
				assertRefused(t, RequireOwnerRule(declared, OwnerReadsMergeReports), route)
				batch := &pgx.Batch{}
				err = QueueReadAsOwner(declared, tx, batch, OwnerReadsMergeReports, func(b *pgx.Batch) {
					t.Error("third-route queued merge-report callback ran")
					b.Queue(`select 1/0`)
				})
				assertRefused(t, err, route)
				if batch.Len() != 0 {
					t.Fatalf("third-route merge report queued %d statements, want none", batch.Len())
				}
				if got := readProbe(t, declared, tx); !slices.Equal(got, []int{1}) {
					t.Fatal(got)
				}
			})
		}
		t.Run("system contexts keep read and write authority", func(t *testing.T) {
			if err := AsOwnerIn(background, system.Pool, OwnerReadsMergeReports, func(q Queryer) error {
				if got := readProbe(t, background, q); !slices.Equal(got, []int{1, 2, 3}) {
					t.Fatal(got)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			tx, err := system.Pool.Begin(background)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(background) }()
			if err := AsOwner(background, tx, OwnerReadsMergeReports, func(tx pgx.Tx) error {
				_, err := tx.Exec(background, `insert into rls_probe values (50, 'PRIV')`)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if err := RunWrite(background, tx, func(b *WriteBatch) error {
				QueueAsOwner(b, OwnerReadsMergeReports, func(b *WriteBatch) {
					b.Queue("", `insert into rls_probe values (51, 'PRIV')`)
				})
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			batch := &pgx.Batch{}
			var rawRead []int
			if err := QueueReadAsOwner(background, tx, batch, OwnerReadsMergeReports, func(b *pgx.Batch) {
				b.Queue(probeRows).QueryRow(func(row pgx.Row) error { return row.Scan(&rawRead) })
			}); err != nil {
				t.Fatal(err)
			}
			if err := tx.SendBatch(background, batch).Close(); err != nil || !slices.Equal(rawRead, []int{1, 2, 3, 50, 51}) {
				t.Fatalf("system raw-batch read=%v: %v", rawRead, err)
			}
			var role string
			if err := tx.QueryRow(background, `select current_user::text`).Scan(&role); err != nil || IsRequestRole(role) {
				t.Fatalf("system role=%q: %v", role, err)
			}
			if got := readProbe(t, background, tx); !slices.Equal(got, []int{1, 2, 3, 50, 51}) {
				t.Fatal(got)
			}
			if err := tx.Rollback(background); err != nil {
				t.Fatal(err)
			}
			assertNoWrites(t)
		})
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
