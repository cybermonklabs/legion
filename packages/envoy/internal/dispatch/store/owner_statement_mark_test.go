//go:build testhooks

package store

import (
	"context"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// TestTheOwnerMarkHoldsForItsStatementAlone: a statement that AsOwnerIn marks runs as the owner, and each statement
// beside it as the request role. So does what the viewer source sends while a marked statement waits for its viewer, and
// what a transaction sends while its viewer source runs and after.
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
	requireRoles := func(what string, ctx context.Context, q Queryer) {
		t.Helper()
		var marked string
		before := role(ctx, q)
		if err := AsOwnerIn(ctx, q, probeRule, func(q Queryer) error { marked = role(ctx, q); return nil }); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if after := role(ctx, q); before != RequestRole || marked != owner || after != RequestRole {
			t.Errorf("%s runs as %s, then as %s under the owner's mark, then as %s; want %s, %s, %s", what, before, marked, after, RequestRole, owner, RequestRole)
		}
	}
	var resolvedAs []string
	present := WithOwnerRules(WithViewerSource(context.Background(), func(ctx context.Context) (*PreparedViewer, error) {
		resolvedAs = append(resolvedAs, role(WithViewer(ctx, reader), request))
		return prepared, nil
	}), "GET /probe", []ownerrule.Rule{probeRule})

	for name, ctx := range map[string]context.Context{"the present": present, "the past": inThePast(present)} {
		requireRoles("a statement on the pool in "+name, ctx, request)
		resolves := 0
		tx, err := request.BeginTx(WithTransactionViewerSource(ctx, func(ctx context.Context, tx pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
			resolves++
			requireRoles("a transaction's viewer source in "+name, ctx, tx)
			return ctx, prepared, nil
		}), pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		if resolves != 1 {
			t.Errorf("the transaction in %s resolved its viewer %d times, want once", name, resolves)
		}
		requireRoles("a transaction in "+name, ctx, tx)
		if err := tx.Rollback(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if len(resolvedAs) == 0 || slices.ContainsFunc(resolvedAs, func(ran string) bool { return ran != RequestRole }) {
		t.Errorf("the viewer source's own statements ran as %v, want each as %s", resolvedAs, RequestRole)
	}
}
