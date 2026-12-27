package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

func TestTheObserverSeesExactlyTheStatementsThatRunAsTheRequestRole(t *testing.T) {
	t.Parallel()
	_, request := openRequestProbe(t)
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
	read(asof.WithCut(ctx, asof.CutAt(time.Now())), request, "a statement on the pool at a cut")
	read(WithSystemWork(ctx), request, "the server's own work")
	readAsOwnerIn(request, "an owner read on the pool")
	pooled := &pgx.Batch{}
	for _, label := range []string{"the first member of a batch", "the second member of a batch"} {
		pooled.Queue(ask(label)).QueryRow(keep(ask(label)))
	}
	if err := request.SendBatch(ctx, pooled).Close(); err != nil {
		t.Fatalf("send a batch on the pool: %v", err)
	}

	atCut := asof.WithCut(ctx, asof.CutAt(time.Now()))
	past, err := request.Begin(atCut)
	if err != nil {
		t.Fatal(err)
	}
	read(atCut, past, "a statement of a transaction at a cut")
	readAsOwnerIn(past, "an owner read of a transaction at a cut")
	read(atCut, past, "a statement after an owner read at a cut")
	failing, err := past.Begin(atCut)
	if err != nil {
		t.Fatal(err)
	}
	if err := AsOwnerIn(ctx, failing, probeRule, func(q Queryer) error {
		var quotient int
		return q.QueryRow(ctx, "select 1 / 0").Scan(&quotient)
	}); err == nil {
		t.Fatal("Postgres divided by zero, so no owner read failed in the savepoint")
	}
	read(atCut, past, "a statement after an owner read that failed in a savepoint at a cut")
	members := &pgx.Batch{}
	members.Queue(ask("a member of a batch at a cut")).QueryRow(keep(ask("a member of a batch at a cut")))
	if err := past.SendBatch(atCut, members).Close(); err != nil {
		t.Fatalf("send a batch at a cut: %v", err)
	}
	if err := past.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	tx, err := request.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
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
		if role == RequestRole {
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
	if requests, owners := len(want), len(ranAs)-len(want); requests != 15 || owners != 8 {
		t.Errorf("Postgres ran %d statements as %s and %d as the owner, want 15 and 8", requests, RequestRole, owners)
	}
}
