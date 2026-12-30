//go:build testhooks

package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

func isPoolTx(tx pgx.Tx) bool {
	_, plain := tx.(*pgxpool.Tx)
	return plain
}

func TestTheObserverSeesExactlyTheStatementsThatRunAsTheRequestRole(t *testing.T) {
	t.Parallel()
	_, request := openRequestProbe(t)
	request.under([]Decorator{pastDecorator})
	var seen []string
	given := map[string][]any{}
	request.request.observe = func(_ context.Context, sql string, args []any) {
		seen = append(seen, sql)
		given[sql] = args
	}
	ctx := WithOwnerRules(WithViewer(context.Background(), Viewer{Open: true}), "POST /probe", []OwnerRule{probeRule})

	ranAs := map[string]string{}
	ask := func(label string) string { return `select current_user::text /* ` + label + ` */` }
	keep := func(sql string) func(pgx.Row) error {
		return func(row pgx.Row) error {
			var role string
			err := row.Scan(&role)
			ranAs[sql] = role
			return err
		}
	}
	read := func(ctx context.Context, q Queryer, label string, args ...any) {
		t.Helper()
		if err := keep(ask(label))(q.QueryRow(ctx, ask(label), args...)); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
	}
	readAsOwnerIn := func(q Queryer, label string) {
		t.Helper()
		if err := AsOwnerIn(ctx, q, probeRule, func(q Queryer) error { read(ctx, q, label); return nil }); err != nil {
			t.Fatalf("%s: %v", label, err)
		}
	}

	read(ctx, request, "a statement on the pool")
	read(ctx, request, "a statement on the pool in a mode of its own", pgx.QueryExecModeDescribeExec)
	read(inThePast(ctx), request, "a statement of the past on the pool")
	read(WithSystemWork(ctx), request, "the server's own work")
	readAsOwnerIn(request, "an owner read on the pool")
	pooled := &pgx.Batch{}
	for _, label := range []string{"the first member of a batch", "the second member of a batch"} {
		pooled.Queue(ask(label)).QueryRow(keep(ask(label)))
	}
	if err := request.SendBatch(ctx, pooled).Close(); err != nil {
		t.Fatalf("send a batch on the pool: %v", err)
	}

	past := inThePast(ctx)
	then, err := request.Begin(past)
	if err != nil {
		t.Fatal(err)
	}
	read(past, then, "a statement of a transaction of the past")
	readAsOwnerIn(then, "an owner read of a transaction of the past")
	read(past, then, "a statement after an owner read of the past")
	failing, err := then.Begin(past)
	if err != nil {
		t.Fatal(err)
	}
	if err := AsOwnerIn(ctx, failing, probeRule, func(q Queryer) error {
		var quotient int
		return q.QueryRow(ctx, "select 1 / 0").Scan(&quotient)
	}); err == nil {
		t.Fatal("Postgres divided by zero, so no owner read failed in the savepoint")
	}
	read(past, then, "a statement after an owner read that failed in a savepoint of the past")
	members := &pgx.Batch{}
	members.Queue(ask("a member of a batch of the past")).QueryRow(keep(ask("a member of a batch of the past")))
	if err := then.SendBatch(past, members).Close(); err != nil {
		t.Fatalf("send a batch of the past: %v", err)
	}
	if err := then.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	tx, err := request.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if under := unwrapped(tx).(*requestTx).Tx; !isPoolTx(under) {
		t.Errorf("an observed request transaction stands on a %T, want the pool's own, which alone sends a batch in one trip", under)
	}
	read(ctx, tx, "a statement of a transaction")
	if err := AsOwner(ctx, tx, probeRule, func(tx pgx.Tx) error { read(ctx, tx, "an owner step"); return nil }); err != nil {
		t.Fatalf("run an owner step: %v", err)
	}
	read(ctx, tx, "a statement after an owner step")
	readAsOwnerIn(tx, "an owner read of a transaction")
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := AsOwner(ctx, savepoint, probeRule, func(tx pgx.Tx) error { read(ctx, tx, "an owner step of a savepoint"); return nil }); err != nil {
		t.Fatalf("run an owner step in a savepoint: %v", err)
	}
	read(ctx, savepoint, "a statement of a savepoint")
	if err := savepoint.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	reading, err := request.conn.BeginRead(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if under := reading.(*requestTx).Tx; !isPoolTx(under) {
		t.Errorf("an observed read's transaction stands on a %T, want the pool's own", under)
	}
	read(ctx, reading, "a statement of a read's transaction")
	for _, on := range []struct {
		of string
		tx pgx.Tx
	}{{"a read's transaction", reading}, {"a request's transaction", tx}} {
		for way, send := range map[string]func(context.Context, pgx.Tx, *pgx.Batch) pgx.BatchResults{
			"in one trip": request.SendTxBatchInOneTrip, "unnamed": request.conn.SendTxBatchUnnamed,
		} {
			label := "a member of a batch sent " + way + " on " + on.of
			batch := &pgx.Batch{}
			batch.Queue(ask(label)).QueryRow(keep(ask(label)))
			if err := send(ctx, on.tx, batch).Close(); err != nil {
				t.Fatalf("%s: %v", label, err)
			}
		}
	}
	if err := reading.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	fillsAPart := ask("an owner write that fills a part") + ` where length($1::text) > 0`
	takesAValue := ask("a write that takes a value") + ` where length($1::text) > 0`
	if err := RunWrite(ctx, tx, func(b *WriteBatch) error {
		queue := func(b *WriteBatch, sql string, args ...any) { b.Queue("", sql, args...).QueryRow(keep(sql)) }
		queue(b, ask("a write before the owner section"))
		QueueAsOwner(b, probeRule, func(b *WriteBatch) {
			queue(b, fillsAPart, strings.Repeat("x", sendBound))
			queue(b, ask("an owner write that the next part sends")+` where length($1::text) > 0`, "x")
		})
		queue(b, ask("a write after the owner section"))
		queue(b, takesAValue, "a value")
		return nil
	}); err != nil {
		t.Fatalf("send a write batch with an owner section over two parts: %v", err)
	}

	var want []string
	for sql, role := range ranAs {
		if IsRequestRole(role) {
			want = append(want, sql)
		}
	}
	slices.Sort(want)
	slices.Sort(seen)
	if !slices.Equal(seen, want) {
		t.Errorf("the observer saw\n%s\nand Postgres ran as %s\n%s", strings.Join(seen, "\n"), RequestRole, strings.Join(want, "\n"))
	}
	if !slices.Equal(given[takesAValue], []any{"a value"}) {
		t.Errorf("the observer was given the arguments %v, want the statement's own", given[takesAValue])
	}
	if requests, owners := len(want), len(ranAs)-len(want); requests != 20 || owners != 8 {
		t.Errorf("Postgres ran %d statements as %s and %d as the owner, want 20 and 8", requests, RequestRole, owners)
	}
}
