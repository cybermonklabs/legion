//go:build testhooks

package rest_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// A write that takes its turn commits under the block schema that its request runs under, through
// each of the server's three ways to open it: the write that an install overtakes stores nothing,
// and its repeat stores its row once. The caller holds the transaction that its opening got.
//
//nolint:paralleltest // it swaps pmdoc's block schema for the whole process and sets an environment variable to claim it (pmdoctest.UseBlockSchema, t.Setenv).
func TestAWriteOpenedInItsTurnCommitsUnderItsRequestsBlockSchema(t *testing.T) {
	type opening = func(ctx context.Context, tx pgx.Tx) error
	owner := store.IssueOwner("FENCE-1")
	loads := 0
	for _, way := range []struct {
		name  string
		open  func(ctx context.Context, server *core.Server, opening opening) (pgx.Tx, error)
		loads int
	}{
		{name: "without a bound", open: func(ctx context.Context, server *core.Server, opening opening) (pgx.Tx, error) {
			return server.BeginInTurn(ctx, opening)
		}},
		{name: "under a bound", open: func(ctx context.Context, server *core.Server, opening opening) (pgx.Tx, error) {
			bounded, _ := core.WithTransactionBound(ctx)
			return server.BeginInTurn(bounded, opening)
		}},
		{name: "after a load", loads: 2, open: func(ctx context.Context, server *core.Server, opening opening) (pgx.Tx, error) {
			return server.BeginInTurnLoading(ctx, store.TurnLoad{
				Owner:  owner,
				Key:    "fenced opening",
				Needed: func() bool { return true },
				Load:   func(context.Context) error { loads++; return nil },
			}, opening)
		}},
	} {
		t.Run(way.name, func(t *testing.T) {
			pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
			ctx := testwait.Context(t)
			server := &core.Server{Deps: core.Deps{Store: storetest.Open(t)}}
			pool := server.Deps.Store.Pool
			if _, err := pool.Exec(ctx, `create table fenced_opening_probe (attempt integer)`); err != nil {
				t.Fatal(err)
			}
			attempts := 0
			loads = 0
			_, err := docs.UnderTransactionSchema(ctx, func(ctx context.Context) (struct{}, error) {
				attempts++
				var opened pgx.Tx
				tx, err := way.open(ctx, server, func(ctx context.Context, tx pgx.Tx) error {
					opened = tx
					return store.LockOwner(ctx, tx, owner)
				})
				if err != nil {
					return struct{}{}, err
				}
				defer tx.Rollback(ctx)
				if tx != opened {
					t.Error("the caller holds another transaction than its opening got")
				}
				if _, err := tx.Exec(ctx, `insert into fenced_opening_probe values ($1)`, attempts); err != nil {
					return struct{}{}, err
				}
				if attempts == 1 {
					if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
						return struct{}{}, err
					}
				}
				return struct{}{}, tx.Commit(ctx)
			})
			if err != nil {
				t.Fatalf("the write that an install overtook once: %v", err)
			}
			var rows, attempt int
			if err := pool.QueryRow(ctx, `select count(*), coalesce(min(attempt), 0) from fenced_opening_probe`).Scan(&rows, &attempt); err != nil {
				t.Fatal(err)
			}
			if rows != 1 || attempt != 2 {
				t.Errorf("the write stored %d rows, the first of its attempt %d, want one row of attempt 2", rows, attempt)
			}
			if loads != way.loads {
				t.Errorf("the write loaded %d times over its two attempts, want %d", loads, way.loads)
			}
		})
	}
}
