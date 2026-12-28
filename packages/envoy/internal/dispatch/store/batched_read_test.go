package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/poolguard"
)

type batchedViewerTestKey struct{}

func batchedViewerContext(viewer Viewer, check func([]int) (context.Context, error)) context.Context {
	ctx := WithViewerSource(context.Background(), func(context.Context) (*PreparedViewer, error) { return Prepare(viewer) })
	ctx = WithOwnerRules(ctx, "GET /batched", []OwnerRule{OwnerReadsAccess})
	return WithBatchedViewerSource(ctx, func(_ context.Context, queue OwnerQueue) (func() (context.Context, error), error) {
		var all []int
		read, err := queue(OwnerReadsAccess, probeRows)
		if err != nil {
			return nil, err
		}
		read.QueryRow(func(row pgx.Row) error { return row.Scan(&all) })
		return func() (context.Context, error) { return check(all) }, nil
	})
}

// TestABatchedReadSetsItsViewerAheadOfItsFirstStatements reads the role and the viewer in the statements
// that travel with the begin, beside a grant read that runs as the owner.
func TestABatchedReadSetsItsViewerAheadOfItsFirstStatements(t *testing.T) {
	t.Parallel()
	_, request := openRequestProbe(t)
	viewer := Viewer{Sees: []string{"PUB"}, Person: "carol@example.com", Session: "a-session", HeldTo: "PUB"}
	ctx := batchedViewerContext(viewer, func(all []int) (context.Context, error) {
		if !slices.Equal(all, []int{1, 2, 3}) {
			t.Errorf("the grant read sees the rows %v, want every row, as the owner", all)
		}
		return context.WithValue(context.Background(), batchedViewerTestKey{}, "snapshot"), nil
	})
	held, read, err := request.TakeBatchedRead(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Release(held)
	var first, second []int
	var role, person, session, project string
	var sees []string
	var open bool
	if err := read.Begin(held, func(batch *pgx.Batch) {
		batch.Queue(probeRows).QueryRow(func(row pgx.Row) error { return row.Scan(&first) })
		batch.Queue(`select current_user::text, dispatch_viewer_projects(), dispatch_viewer_person(), dispatch_viewer_session(), dispatch_viewer_project(), dispatch_viewer_open()`).
			QueryRow(func(row pgx.Row) error { return row.Scan(&role, &sees, &person, &session, &project, &open) })
	}); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(first, []int{1}) || role != RequestRole || !slices.Equal(sees, viewer.Sees) || person != viewer.Person || session != viewer.Session || project != viewer.HeldTo || open {
		t.Errorf("a statement beside the begin sees the rows %v as %s with sees=%v person=%s session=%s project=%s open=%t, want row 1 as %s with %+v",
			first, role, sees, person, session, project, open, RequestRole, viewer)
	}
	if got := TransactionContext(read.Tx()); got == nil || got.Value(batchedViewerTestKey{}) != "snapshot" {
		t.Errorf("the transaction carries the context %v, want its check's", got)
	}
	batch := &pgx.Batch{}
	batch.Queue(probeRows).QueryRow(func(row pgx.Row) error { return row.Scan(&second) })
	if err := read.Send(held, batch, true); err != nil || !slices.Equal(second, []int{1}) {
		t.Errorf("the last statements see the rows %v (%v), want row 1", second, err)
	}
	if status := read.conn.Conn().PgConn().TxStatus(); status != 'I' {
		t.Errorf("the connection stands in transaction status %c after the last statements, want idle", status)
	}
	read.Release(held)
	if err := poolguard.Check(held); err != nil {
		t.Errorf("a released read still marks its caller: %v", err)
	}
	if got := readProbe(t, WithViewer(context.Background(), Viewer{Sees: []string{"PRIV"}}), request); !slices.Equal(got, []int{2}) {
		t.Errorf("the next reader of the connection sees the rows %v, want row 2", got)
	}
}

func TestABatchedReadIsRefusedWhereItsViewerIsNotShown(t *testing.T) {
	t.Parallel()
	system, request := openRequestProbe(t)
	viewer := Viewer{Sees: []string{"PUB"}}
	if _, _, err := request.TakeBatchedRead(context.Background()); !errors.Is(err, ErrNoViewer) {
		t.Errorf("a read with no viewer: %v, want ErrNoViewer", err)
	}
	unchecked := WithViewerSource(context.Background(), func(context.Context) (*PreparedViewer, error) { return Prepare(viewer) })
	if _, _, err := request.TakeBatchedRead(unchecked); !errors.Is(err, ErrNoTransactionViewer) {
		t.Errorf("a read whose viewer nothing checks in its snapshot: %v, want ErrNoTransactionViewer", err)
	}
	if _, err := request.Acquire(unchecked); !errors.Is(err, ErrRequestPoolRefuses) {
		t.Errorf("a bare connection of the request pool: %v, want ErrRequestPoolRefuses", err)
	}

	changed := errors.New("the viewer changed")
	for name, ctx := range map[string]context.Context{
		"the check refuses the viewer":           batchedViewerContext(viewer, func([]int) (context.Context, error) { return nil, changed }),
		"the route does not declare the rule":    WithOwnerRules(batchedViewerContext(viewer, nil), "GET /undeclared", nil),
		"a first statement needs a refused rule": batchedViewerContext(viewer, func([]int) (context.Context, error) { return context.Background(), nil }),
	} {
		held, read, err := request.TakeBatchedRead(ctx)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if _, _, err := request.TakeBatchedRead(held); !errors.Is(err, poolguard.ErrNestedAcquire) {
			t.Errorf("%s: a second read beside a held one: %v, want ErrNestedAcquire", name, err)
		}
		err = read.Begin(held, func(batch *pgx.Batch) {
			if name == "a first statement needs a refused rule" {
				batch.Queue(`select * from dispatch_issue_inherited_values(array['PUB-1'], null)`)
			}
		})
		if !errors.Is(err, changed) && !errors.Is(err, ErrOwnerRuleNotDeclared) {
			t.Errorf("%s: Begin answers %v, want the refusal", name, err)
		}
		conn := read.conn.Conn()
		read.Release(held)
		if status := conn.PgConn().TxStatus(); status != 'I' {
			t.Errorf("%s: the released connection stands in transaction status %c, want idle", name, status)
		}
	}

	held, read, err := request.TakeBatchedRead(WithSystemWork(context.Background()))
	if err != nil {
		t.Fatal(err)
	}
	defer read.Release(held)
	var all []int
	if err := read.Begin(held, func(batch *pgx.Batch) {
		batch.Queue(probeRows).QueryRow(func(row pgx.Row) error { return row.Scan(&all) })
	}); err != nil || !slices.Equal(all, []int{1, 2, 3}) || read.conn.Conn().Config().User != system.Pool.Config().ConnConfig.User {
		t.Errorf("the server's own work reads the rows %v (%v), want every row on the system pool", all, err)
	}
}
