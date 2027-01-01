//go:build testhooks

package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestASuccessfulOwedBuildWhoseRestoreFailsDoesNotFailTheIndex(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database, _ := owedStore(t, map[string]string{
		"0001_t.up.sql": "create table things (id integer, kind text)",
		"0002_k.up.sql": markedSQL("things_kind", "things (kind)"),
	})
	config := database.Pool.Config()
	original := config.ConnConfig.Tracer
	config.ConnConfig.Tracer = multitracer.New(original, &restoreRejector{})
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	building := withTestDeadline(t, &Store{Pool: NewPool(pool), storeSettings: database.storeSettings})
	building.Pool.roles = 0
	t.Cleanup(building.Pool.Close)
	built, err := building.BuildOwedIndexes(ctx, nil, nil)
	var failure *IndexBuildFailure
	if errors.As(err, &failure) {
		t.Fatalf("a successful statement was classified as a failed index: %v", err)
	}
	var retry *OwedIndexRetry
	if !errors.As(err, &retry) {
		t.Fatalf("restore = %v, built %v; want a retryable restore error", err, built)
	}
	if _, valid, found := indexValidity(t, database, "things_kind"); !found || !valid {
		t.Fatal("the successful statement's index is not valid")
	}
}

type restoreRejector struct{ finished bool }

func (s *restoreRejector) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if s.finished && len(data.Args) == 2 && data.Args[0] == "role" {
		data.Args[1] = "the_test_role_that_does_not_exist"
	}
	return ctx
}

func (s *restoreRejector) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if data.CommandTag.String() == "CREATE INDEX" {
		s.finished = true
	}
}
