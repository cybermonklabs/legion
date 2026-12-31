package store

import (
	"context"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

type leavingCaller struct{ leave context.CancelFunc }

func (leavingCaller) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (c leavingCaller) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if ReadSQLState(data.Err).Is(pgerrcode.QueryCanceled) {
		c.leave()
	}
}

func TestTheSizeReadSkipsWhatATimeoutEndedOnlyWhileItsCallerWaits(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		left bool
	}{
		{"a statement timeout", false},
		{"a cancelled statement whose caller left", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx, leave := context.WithCancel(testwait.Context(t))
			defer leave()
			database := openTestStoreWithPool(t, func(config *pgxpool.Config) {
				config.ConnConfig.RuntimeParams["search_path"] = "stand_in, pg_catalog, public"
				if row.left {
					config.ConnConfig.Tracer = leavingCaller{leave}
				}
			})
			seedSearchItemsExec(t, database, "the stand-in's schema", `create schema stand_in`)
			seedSearchItemsExec(t, database, "the relations to size", `create table stand_in.sized (id int primary key)`)
			seedSearchItemsExec(t, database, "the stand-in", `create function stand_in.pg_total_relation_size(oid) returns bigint language plpgsql as $$
				begin raise exception 'canceling statement due to statement timeout' using errcode = 'query_canceled'; end $$`)
			sizes := NewDBSizes(database.Pool, metrics.New(), DBSizeInterval)
			complete, err := sizes.read(ctx)
			served := sizes.latest.Load()
			if row.left {
				if complete || ReadCancellation(ctx, err) != CallerLeft || served != nil {
					t.Fatalf("the read answered %t, %v and serves %+v, want the cancelled statement's error and nothing served", complete, err, served)
				}
				return
			}
			if complete || err != nil || served.size("table", "sized") != nil || served.size("index", "sized_pkey") == nil {
				t.Fatalf("the read answered %t, %v and serves %+v, want an incomplete read that sized the index alone", complete, err, served)
			}
		})
	}
}
