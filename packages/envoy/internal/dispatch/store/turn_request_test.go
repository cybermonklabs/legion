//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestAWriterOnTheRequestPoolKeepsItsViewerAndWaitsInTheServersOrder(t *testing.T) {
	t.Parallel()
	system, request := openRequestProbe(t)
	server, app := &turnProcess{t: t, name: "the server's pool", pool: system.Pool}, &turnProcess{t: t, name: "the request pool", pool: request}
	var login string
	if err := system.Pool.QueryRow(t.Context(), `select current_user::text`).Scan(&login); err != nil {
		t.Fatal(err)
	}
	issue := IssueOwner("TRN-1")
	requireConnections := func(when string, inServer, inApp int32) {
		t.Helper()
		if gotServer, gotApp := server.connections(), app.connections(); gotServer != inServer || gotApp != inApp {
			t.Errorf("%s: %d connections of the server's pool and %d of the request pool are in use, want %d and %d", when, gotServer, gotApp, inServer, inApp)
		}
	}
	requireTries := func(what string, got []probeSight, want ...probeSight) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Errorf("%s saw %+v in its tries, want %+v", what, got, want)
		}
	}

	holder := server.begin(turnBackground(t), "the server's write", issue)
	var asRequest, asServer []probeSight
	var sees atomic.Pointer[[]string]
	sees.Store(&[]string{"PUB", "PRIV"})
	viewed := WithViewerSource(turnRequestContext(t), func(context.Context) (*PreparedViewer, error) {
		return Prepare(Viewer{Person: "carol@example.com", Sees: *sees.Load()})
	})
	waiting := app.start(viewed, "the request's write", seeProbeAndLock(&asRequest, issue))
	server.awaitCounts("the request behind the server's write", turnCounts{inMemory: 1, working: 1})
	requireConnections("while the request waits", 1, 0)
	sees.Store(&[]string{"PUB"})
	requireTurnCommit(t, holder)
	written := app.granted(waiting, "the request's write")
	requireTries("the request's write", asRequest, probeSight{Role: RequestRole, IDs: []int{1, 2}}, probeSight{Role: RequestRole, IDs: []int{1}})

	behind := app.start(WithSystemWork(turnBackground(t)), "the server's own work", seeProbeAndLock(&asServer, issue))
	server.awaitCounts("the server's own work behind the request", turnCounts{inMemory: 1, working: 1})
	requireConnections("while the server's own work waits", 0, 1)
	if _, err := written.Exec(viewed, `insert into rls_probe values (4, 'PRIV')`); !refusedByPolicy(err) {
		t.Errorf("the request wrote a row of a project that its viewer lost while it waited: %v", err)
	}
	if err := written.Rollback(viewed); err != nil {
		t.Fatal(err)
	}
	own := app.granted(behind, "the server's own work")
	requireConnections("while the server's own work has its turn", 1, 0)
	requireTurnCommit(t, own)
	all := probeSight{Role: login, IDs: []int{1, 2, 3}}
	requireTries("the server's own work", asServer, all, all)
	server.requireNobodyLeft()
}

func TestAnOwnerRuleInATurnsOpeningRunsAsTheOwnerAndGivesTheRequestBack(t *testing.T) {
	t.Parallel()
	_, request := openRequestProbe(t)
	viewer := Viewer{Person: "carol@example.com", Sees: []string{"PUB"}}
	prepared, err := Prepare(viewer)
	if err != nil {
		t.Fatal(err)
	}
	type resolvedKey struct{}
	ctx := WithTransactionViewerSource(WithViewer(turnRequestContext(t), viewer),
		func(ctx context.Context, _ pgx.Tx, _ pgx.TxOptions) (context.Context, *PreparedViewer, error) {
			return context.WithValue(ctx, resolvedKey{}, "in the transaction"), prepared, nil
		})
	require := func(tx pgx.Tx) error {
		if resolved := TransactionContext(tx); resolved == nil || resolved.Value(resolvedKey{}) == nil {
			return errors.New("the transaction does not tell the context that its viewer's source returned")
		}
		var owner, after []int
		if err := errors.Join(
			AsOwner(ctx, tx, probeRule, func(tx pgx.Tx) error { return tx.QueryRow(ctx, probeRows).Scan(&owner) }),
			tx.QueryRow(ctx, probeRows).Scan(&after),
		); err != nil {
			return err
		}
		if all := []int{1, 2, 3}; !slices.Equal(owner, all) || !slices.Equal(after, []int{1}) {
			return fmt.Errorf("as the owner it read %v, and as the request %v; want %v and [1]", owner, after, all)
		}
		return nil
	}
	tx, err := request.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		if err := require(savepoint); err != nil {
			return fmt.Errorf("in a savepoint: %w", err)
		}
		return errors.Join(savepoint.Commit(ctx), require(tx), LockOwner(ctx, tx, IssueOwner("TRN-1")))
	})
	if err != nil {
		t.Fatalf("in the opening: %v", err)
	}
	requireTurnCommit(t, tx)
}
