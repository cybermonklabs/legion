//go:build testhooks

package store

import (
	"context"
	"errors"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
)

// TestTheOwnerMarkHoldsForItsStatementAlone: a statement that AsOwnerIn marks runs as the owner, and each statement
// beside it as the request role, or on the pool in the past as the owner, held to its reader. So does what the viewer
// source sends while a marked statement waits for its viewer, and what a transaction sends before and after its viewer
// source starts it again.
func TestTheOwnerMarkHoldsForItsStatementAlone(t *testing.T) {
	t.Parallel()
	system, request := openRequestProbe(t)
	request.under([]Decorator{pastDecorator})
	owner := system.Pool.Config().ConnConfig.User
	reader := Viewer{Sees: []string{"PUB"}}
	prepared, err := Prepare(reader)
	if err != nil {
		t.Fatal(err)
	}
	role := func(ctx context.Context, q Queryer) (ran string) {
		t.Helper()
		if err := q.QueryRow(ctx, `select current_user::text`).Scan(&ran); err != nil {
			t.Fatal(err)
		}
		return ran
	}
	requireRoles := func(what, want string, ctx context.Context, q Queryer) {
		t.Helper()
		var marked string
		before := role(ctx, q)
		if err := AsOwnerIn(ctx, q, probeRule, func(q Queryer) error { marked = role(ctx, q); return nil }); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if after := role(ctx, q); before != want || marked != owner || after != want {
			t.Errorf("%s runs as %s, then as %s under the owner's mark, then as %s; want %s, %s, %s", what, before, marked, after, want, owner, want)
		}
	}
	var resolvedAs []string
	present := WithOwnerRules(WithViewerSource(context.Background(), func(ctx context.Context) (*PreparedViewer, error) {
		resolvedAs = append(resolvedAs, role(WithViewer(ctx, reader), request))
		return prepared, nil
	}), "GET /probe", []ownerrule.Rule{probeRule})

	for name, when := range map[string]struct {
		ctx    context.Context
		onPool string
	}{
		"the present": {present, RequestRole},
		"the past":    {inThePast(present), owner + heldToItsReader},
	} {
		ctx, onPool := when.ctx, when.onPool
		resolvedAs = nil
		requireRoles("a statement on the pool in "+name, onPool, ctx, request)
		attempts, restarts := 0, 0
		tx, err := request.BeginTx(WithTransactionViewerSource(ctx, func(ctx context.Context, tx pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
			attempts++
			requireRoles("a transaction's viewer source in "+name, RequestRole, ctx, tx)
			if attempts > 1 {
				return ctx, prepared, nil
			}
			return ctx, nil, &TransactionViewerRestartError{
				Deadline: time.Now().Add(time.Minute), Expired: errors.New("the test's restart ended"),
				AfterRollback: func(work context.Context) error {
					restarts++
					requireRoles("the work between two attempts in "+name, onPool, work, request)
					return nil
				},
			}
		}), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		if attempts != 2 || restarts != 1 {
			t.Errorf("the transaction in %s took %d attempts and %d restarts, want 2 and 1", name, attempts, restarts)
		}
		requireRoles("a transaction that started again in "+name, RequestRole, ctx, tx)
		if err := tx.Rollback(context.Background()); err != nil {
			t.Fatal(err)
		}
		if len(resolvedAs) == 0 || slices.ContainsFunc(resolvedAs, func(ran string) bool { return ran != onPool }) {
			t.Errorf("the viewer source's own statements in %s ran as %v, want each as %s", name, resolvedAs, onPool)
		}
	}
}
