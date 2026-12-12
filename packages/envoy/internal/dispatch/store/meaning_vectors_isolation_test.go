package store

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMeaningVectorCopiesRequireReadCommitted(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	if _, err := db.Pool.Exec(ctx, `insert into embeddings (kind,id,text_snapshot,content_hash,embedded_hash,embedding,model,embedded_at)
		values ('issue','LABL-1','test','v1','v1',('[' || array_to_string(array_fill(0.01::real,array[1536]),',') || ']')::vector,'test',now());
		update meaning_vectors_fill set kind='issue', id='', done=false, paused=false, requires_backup=false`); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`update embeddings set model='other' where kind='issue' and id='LABL-1'`,
		`select * from meaning_vectors_fill_batch(200)`,
	} {
		tx, err := db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
		if err != nil {
			t.Fatal(err)
		}
		_, copyErr := tx.Exec(ctx, statement)
		if err := tx.Rollback(context.Background()); err != nil {
			t.Fatal(err)
		}
		var pgErr *pgconn.PgError
		if !errors.As(copyErr, &pgErr) || pgErr.Code != "25001" {
			t.Fatalf("repeatable-read copy %q returned %v, want isolation error 25001", statement, copyErr)
		}
	}
	// Controls: the same copy paths remain available at the default isolation.
	if _, err := db.Pool.Exec(ctx, `update embeddings set model='other' where kind='issue' and id='LABL-1'`); err != nil {
		t.Fatalf("read-committed embedding copy: %v", err)
	}
	if _, err := db.FillMeaningVectorsBatch(ctx); err != nil {
		t.Fatalf("read-committed fill: %v", err)
	}
}
