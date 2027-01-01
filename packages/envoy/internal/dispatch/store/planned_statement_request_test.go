//go:build testhooks

package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAReadBesideAnotherReadsItsSnapshotAsItsReader(t *testing.T) {
	t.Parallel()
	background := context.Background()
	system, _ := openRequestProbe(t)
	request, err := openRequestPool(background, system.Pool, asRequestRole, 3)
	if err != nil {
		t.Fatal(err)
	}
	viewed := WithViewer(background, Viewer{Sees: []string{"PUB"}})
	begin := func() pgx.Tx {
		t.Helper()
		tx, err := request.BeginTx(viewed, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(background) })
		return tx
	}
	holders := []pgx.Tx{begin(), begin(), begin()}
	var snapshot string
	if err := holders[0].QueryRow(viewed, `select pg_export_snapshot()`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	execFixture(t, background, system, "write after the snapshot", `insert into rls_probe values (4, 'PUB'), (5, 'PRIV')`)
	wait := func() context.Context {
		bound, cancel := context.WithTimeout(background, 50*time.Millisecond)
		t.Cleanup(cancel)
		return bound
	}
	if tx, err := request.ImportSnapshotAtOnce(viewed, wait(), snapshot); tx != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a read beside another on a full pool answered tx=%v err=%v, want none within its wait", tx, err)
	}
	if err := errors.Join(holders[1].Rollback(background), holders[2].Rollback(background)); err != nil {
		t.Fatal(err)
	}
	for name, reader := range map[string]struct {
		viewer Viewer
		want   []int
	}{
		"the same reader":              {Viewer{Sees: []string{"PUB"}}, []int{1}},
		"a reader of another project":  {Viewer{Sees: []string{"PRIV"}}, []int{2}},
		"a reader who sees no project": {Viewer{}, []int{}},
	} {
		ctx := WithViewer(background, reader.viewer)
		tx, err := request.ImportSnapshotAtOnce(ctx, background, snapshot)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := readProbe(t, ctx, tx); !slices.Equal(got, reader.want) {
			t.Errorf("%s reads %v beside the snapshot, want %v", name, got, reader.want)
		}
		planned, err := request.PlanTxStatement(ctx, tx, time.Minute, `select id from rls_probe where $1::bool order by id`, []any{nil}, 1)
		if err != nil {
			t.Fatalf("%s plans ahead: %v", name, err)
		}
		rows, err := planned.Query(ctx, time.Minute, true)
		if err != nil {
			t.Fatalf("%s reads what it planned: %v", name, err)
		}
		if got, err := pgx.CollectRows(rows, pgx.RowTo[int]); err != nil || !slices.Equal(got, reader.want) {
			t.Errorf("%s reads %v, %v with a statement planned ahead, want %v", name, got, err, reader.want)
		}
		ruled := WithOwnerRules(ctx, "GET /probe", nil)
		if _, err := request.PlanTxStatement(ruled, tx, time.Minute, `select * from dispatch_issue_inherited_values($1)`, []any{nil}, 1); !errors.Is(err, ErrOwnerRuleNotDeclared) {
			t.Errorf("%s plans an owner's read that its route does not declare: %v, want it refused", name, err)
		}
		if err := tx.Rollback(background); err != nil {
			t.Fatal(err)
		}
	}
	if got := readProbe(t, viewed, begin()); !slices.Equal(got, []int{1, 4}) {
		t.Errorf("a read of its own reads %v, want the row written after the snapshot too", got)
	}
	if tx, err := request.ImportSnapshotAtOnce(viewed, background, "00000000-00000000-1"); tx != nil || err == nil {
		t.Errorf("a snapshot nobody exported answered tx=%v err=%v, want it refused", tx, err)
	}
	for _, id := range []string{"", "'; select 1", snapshot + "'; select 1", strings.ToLower("0000000A-00000001-1")} {
		var refused *ImportSnapshotError
		if tx, err := request.ImportSnapshotAtOnce(viewed, background, id); tx != nil || !errors.As(err, &refused) || refused.ID != id {
			t.Errorf("%q, no id of a snapshot, answered tx=%v err=%v, want it refused before anything is sent", id, tx, err)
		}
	}
	if err := holders[0].Rollback(background); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the pool to lend only the connection of the read of its own", func() bool { return request.Stat().AcquiredConns() == 1 })
}
