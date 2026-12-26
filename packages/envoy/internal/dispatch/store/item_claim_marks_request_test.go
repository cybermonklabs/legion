package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestItemClaimMarksReadOnlyRequestsAssignNoTransactionID(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	requests, err := OpenRequestPoolForTest(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	defer requests.Close()
	ctx := WithViewer(t.Context(), Viewer{Person: "reader@example.com", Open: true})
	for _, isolation := range []pgx.TxIsoLevel{pgx.ReadCommitted, pgx.RepeatableRead} {
		t.Run(string(isolation), func(t *testing.T) {
			tx, err := requests.BeginTx(ctx, pgx.TxOptions{IsoLevel: isolation, AccessMode: pgx.ReadOnly})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			var writer *string
			var assigned bool
			if err := tx.QueryRow(ctx, `select public.request_pull_request_item_claim_marks(), pg_current_xact_id_if_assigned() is not null`).Scan(&writer, &assigned); err != nil || writer != nil || assigned {
				t.Fatalf("read-only mark probe writer=%v assigned=%t error=%v", writer, assigned, err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestItemClaimMarksRequestBoundariesSettleOnlyTheirCommittedWrites(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"statement", "batch", "transaction"} {
		t.Run(mode, func(t *testing.T) {
			database := openTestStore(t)
			seedContentProjects(t, database)
			changeRow(t, database, `update projects set visibility = 'private' where key = 'SEEDB'`)
			changeRow(t, database, `insert into pull_request_item_claim_marks(repo,number,head_sha) values ('acme/other-writer',99,'other-head')`)
			requests, err := OpenRequestPoolForTest(t.Context(), database.Pool)
			if err != nil {
				t.Fatal(err)
			}
			defer requests.Close()
			ctx := WithViewer(t.Context(), Viewer{Person: "carol", Sees: []string{"SEEDA", "SEEDB"}, Open: true, EveryProject: true})
			changeRow(t, database, `create function item_mark_boundary() returns trigger language plpgsql security definer
				set search_path = pg_catalog, public, pg_temp as $$ begin
				insert into pull_request_item_claim_marks(repo,number,head_sha) values ('acme/own-writer',1,'own-head'); return new; end $$;
				revoke all on function item_mark_boundary() from public;
				create trigger item_mark_boundary after update on issues for each row execute function item_mark_boundary()`)
			const sql = `update issues set title = title || ' changed' where key = 'KEYCASE-1'`
			switch mode {
			case "statement":
				_, err = requests.Exec(ctx, sql)
			case "batch":
				batch := &pgx.Batch{}
				batch.Queue(sql)
				err = requests.SendBatch(ctx, batch).Close()
			case "transaction":
				var tx pgx.Tx
				tx, err = requests.Begin(ctx)
				if err == nil {
					defer func() { _ = tx.Rollback(context.Background()) }()
					_, err = tx.Exec(ctx, sql)
					if err == nil {
						err = tx.Commit(ctx)
					}
				}
			}
			if err != nil {
				t.Fatal(err)
			}
			var own, other int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where repo='acme/own-writer'),
				count(*) filter (where repo='acme/other-writer') from pull_request_item_claim_marks`).Scan(&own, &other); err != nil || own != 0 || other != 1 {
				t.Fatalf("committed boundary own marks=%d other=%d error=%v, want 0 and 1", own, other, err)
			}
		})
	}
}
