package store

import (
	"errors"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A batch must release its earlier locks rather than wait for a writer's later row.
func TestMeaningVectorFillRetriesLockedSpan(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	exec := func(sql string) {
		t.Helper()
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into issues (key, project_key, number, title, created_by, rank)
		values ('LABL-2', 'LABL', 2, 'Another', '{"kind":"user","id":"alice"}', '00000002')`)
	exec(`insert into embeddings (kind, id, text_snapshot, content_hash, embedding, model, embedded_at)
		values ('issue', 'LABL-1', 'test', 'hash', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now())`)
	exec(`update embeddings set embedding = ('[' || array_to_string(array_fill(0.02::real, array[1536]), ',') || ']')::vector,
		model = 'test', embedded_at = now() where kind = 'issue' and id = 'LABL-2'`)
	exec(`truncate meaning_vectors`)
	exec(`update meaning_vectors_fill set kind = 'issue', id = '', done = false, paused = false, requires_backup = false`)
	writer, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Rollback(ctx)
	if _, err := writer.Exec(ctx, `update embeddings set model = 'new' where kind = 'issue' and id = 'LABL-2'`); err != nil {
		t.Fatal(err)
	}
	_, err = db.FillMeaningVectorsBatch(ctx)
	if !errors.Is(err, ErrMeaningVectorsFillPaused) {
		t.Fatalf("locked later row: batch returned %v, want the retry sentinel", err)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("locked later row: batch returned %v, want immediate lock-not-available (55P03), not a wait on the writer", err)
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	// Control: the same span completes when its writer no longer holds a row.
	batch, err := db.FillMeaningVectorsBatch(ctx)
	if err != nil || batch.Written != 2 {
		t.Fatalf("released span: wrote %d, error %v; want both rows", batch.Written, err)
	}
}

func TestMeaningVectorFillRetriesLockedOwner(t *testing.T) {
	t.Parallel()
	db := openLabelTestStore(t)
	ctx := testwait.Context(t)
	for _, sql := range []string{
		`insert into embeddings (kind, id, text_snapshot, content_hash, embedding, model, embedded_at)
		 values ('issue', 'LABL-1', 'test', 'hash', ('[' || array_to_string(array_fill(0.01::real, array[1536]), ',') || ']')::vector, 'test', now())`,
		`truncate meaning_vectors`,
		`update meaning_vectors_fill set kind = 'issue', id = '', done = false, paused = false, requires_backup = false`,
	} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	owner, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Rollback(ctx)
	if _, err := owner.Exec(ctx, `select 1 from issues where key = 'LABL-1' for update`); err != nil {
		t.Fatal(err)
	}
	_, err = db.FillMeaningVectorsBatch(ctx)
	if !errors.Is(err, ErrMeaningVectorsFillPaused) {
		t.Fatalf("locked owner: batch returned %v, want the retry sentinel", err)
	}
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("locked owner: batch returned %v, want immediate lock-not-available (55P03)", err)
	}
	if err := owner.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	batch, err := db.FillMeaningVectorsBatch(ctx)
	if err != nil || batch.Written != 1 {
		t.Fatalf("control after owner unlock: wrote %d, error %v; want one row", batch.Written, err)
	}
}
