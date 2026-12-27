package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/poolguard"
)

type transactionViewerTestKey struct{}

func TestTransactionViewerReplacesSettingsAndKeepsSnapshotContext(t *testing.T) {
	t.Parallel()
	background := context.Background()
	_, request := openRequestProbe(t)
	var ordinary, snapshots atomic.Int64
	ctx := context.WithValue(background, transactionViewerTestKey{}, "caller")
	ctx = WithViewerSource(ctx, func(context.Context) (*PreparedViewer, error) {
		ordinary.Add(1)
		return Prepare(Viewer{Sees: []string{"PUB", "PRIV"}, Open: true})
	})
	ctx = WithOwnerRules(ctx, "GET /boundary", []OwnerRule{OwnerReadsAccess})
	ctx = WithTransactionViewerSource(ctx, func(ctx context.Context, tx pgx.Tx, options pgx.TxOptions) (context.Context, *PreparedViewer, error) {
		if options.IsoLevel != pgx.RepeatableRead || options.AccessMode != pgx.ReadOnly {
			return nil, nil, fmt.Errorf("wrong options: %+v", options)
		}
		if ctx.Value(transactionViewerTestKey{}) != "caller" {
			return nil, nil, errors.New("lost caller context")
		}
		var all []int
		if err := AsOwnerIn(ctx, tx, OwnerReadsAccess, func(q Queryer) error {
			return q.QueryRow(ctx, probeRows).Scan(&all)
		}); err != nil {
			return nil, nil, err
		}
		if !slices.Equal(all, []int{1, 2, 3}) {
			return nil, nil, fmt.Errorf("grant read saw %v", all)
		}
		prepared, err := Prepare(Viewer{Sees: []string{"PUB"}, Person: "fresh@example.com", Session: "fresh-session", HeldTo: "PUB"})
		return context.WithValue(ctx, transactionViewerTestKey{}, snapshots.Add(1)), prepared, err
	})
	ctx = poolguard.WithTransactionTracking(asof.WithCut(ctx, asof.CutAt(time.Now())))
	tx, err := request.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(background) }()
	if ordinary.Load() != 0 || snapshots.Load() != 1 {
		t.Fatalf("ordinary=%d snapshots=%d", ordinary.Load(), snapshots.Load())
	}
	if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1}) {
		t.Fatalf("fresh read=%v", got)
	}
	var role, person, session, project string
	var sees []string
	var open bool
	if err := tx.QueryRow(ctx, `select current_user::text, dispatch_viewer_projects(), dispatch_viewer_person(), dispatch_viewer_session(), dispatch_viewer_project(), dispatch_viewer_open()`).Scan(&role, &sees, &person, &session, &project, &open); err != nil || role != RequestRole || !slices.Equal(sees, []string{"PUB"}) || person != "fresh@example.com" || session != "fresh-session" || project != "PUB" || open {
		t.Fatalf("settings role=%s sees=%v person=%s session=%s project=%s open=%t: %v", role, sees, person, session, project, open, err)
	}
	if got := TransactionContext(tx); got == nil || got.Value(transactionViewerTestKey{}) != int64(1) {
		t.Fatalf("transaction context=%v", got)
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if got := TransactionContext(savepoint); got == nil || got.Value(transactionViewerTestKey{}) != int64(1) {
		t.Fatalf("savepoint context=%v", got)
	}
	if err := savepoint.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := SetViewer(ctx, tx, Viewer{Sees: []string{"PRIV"}}); err != nil {
		t.Fatal(err)
	}
	if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{2}) {
		t.Fatal(got)
	}
	var cleared bool
	if err := tx.QueryRow(ctx, `select current_user = 'dispatch_app' and dispatch_viewer_person() is null and dispatch_viewer_session() is null and dispatch_viewer_project() is null and not dispatch_viewer_open()`).Scan(&cleared); err != nil || !cleared {
		t.Fatalf("SetViewer failed to replace every setting or changed role: %t %v", cleared, err)
	}
}

func TestTransactionViewerFailureRollsBackBeforeReturning(t *testing.T) {
	t.Parallel()
	background := context.Background()
	system, request := openRequestProbe(t)
	for _, row := range []struct {
		name    string
		resolve TransactionViewerSource
	}{
		{"source error", func(ctx context.Context, tx pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
			_, err := tx.Exec(ctx, `insert into rls_probe values (99, 'PUB')`)
			if err != nil {
				return nil, nil, err
			}
			return nil, nil, errors.New("grant failed")
		}},
		{"nil viewer", func(ctx context.Context, _ pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
			return ctx, nil, nil
		}},
		{"settings error", func(ctx context.Context, tx pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
			_, _ = tx.Exec(ctx, `select 1/0`)
			prepared, err := Prepare(Viewer{})
			return ctx, prepared, err
		}},
		{"cancelled source", func(ctx context.Context, _ pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
			cancelled, cancel := context.WithCancel(ctx)
			cancel()
			prepared, err := Prepare(Viewer{})
			return cancelled, prepared, err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ctx := poolguard.WithTransactionTracking(WithTransactionViewerSource(WithViewer(background, Viewer{Sees: []string{"PUB"}}), row.resolve))
			if tx, err := request.Begin(ctx); err == nil || tx != nil {
				if tx != nil {
					_ = tx.Rollback(background)
				}
				t.Fatalf("returned tx=%v err=%v", tx, err)
			}
			if poolguard.HoldsPooledConnection(ctx) {
				t.Fatal("failed boundary retained connection mark")
			}
			if got := readProbe(t, background, system.Pool); !slices.Equal(got, []int{1, 2, 3}) {
				t.Fatalf("failed callback committed %v", got)
			}
		})
	}
	ctx := WithViewerSource(background, func(context.Context) (*PreparedViewer, error) {
		return Prepare(Viewer{Sees: []string{"PUB"}})
	})
	if tx, err := request.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead}); !errors.Is(err, ErrNoTransactionViewer) || tx != nil {
		t.Fatalf("dynamic viewer without boundary tx=%v err=%v", tx, err)
	}
}

func TestIndependentTransactionViewersAndImportedSnapshots(t *testing.T) {
	t.Parallel()
	background := context.Background()
	system, request := openRequestProbe(t)
	exporter, err := system.Pool.BeginTx(background, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = exporter.Rollback(background) }()
	var snapshot string
	if err := exporter.QueryRow(background, `select pg_export_snapshot()`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int64
	ctx := WithTransactionViewerSource(WithViewer(background, Viewer{Sees: []string{"PUB", "PRIV"}}), func(ctx context.Context, _ pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
		call := calls.Add(1)
		project := "PUB"
		if call == 2 {
			project = "PRIV"
		}
		prepared, err := Prepare(Viewer{Sees: []string{project}})
		return context.WithValue(ctx, transactionViewerTestKey{}, call), prepared, err
	})
	first, err := request.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly, BeginQuery: `begin isolation level repeatable read read only; set transaction snapshot ` + QuoteLiteral(snapshot)})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = first.Rollback(background) }()
	second, err := request.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = second.Rollback(background) }()
	if got := readProbe(t, ctx, first); !slices.Equal(got, []int{1}) {
		t.Fatal(got)
	}
	if got := readProbe(t, ctx, second); !slices.Equal(got, []int{2}) {
		t.Fatal(got)
	}
	if TransactionContext(first).Value(transactionViewerTestKey{}) != int64(1) || TransactionContext(second).Value(transactionViewerTestKey{}) != int64(2) || calls.Load() != 2 {
		t.Fatal("independent viewer state was shared")
	}
}
