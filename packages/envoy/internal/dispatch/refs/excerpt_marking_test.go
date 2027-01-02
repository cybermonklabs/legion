package refs

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type markedDocument struct {
	id, issue string
	gone      bool
	state     excerptState
}

func markedID(n int) string {
	return fmt.Sprintf("00000000-0000-4000-8000-%012x", n)
}

func cutRow(version int, target string) excerptRow {
	return excerptRow{target, stampedExcerpt{version: version, block: "b-" + target, text: "the cut of " + target}}
}

func createMarkingProject(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		createReferenceProject(t, tx, "CORE")
		if _, err := tx.Exec(ctx, `
			insert into issues (key, project_key, number, title, created_by, rank)
			values ('CORE-50', 'CORE', 50, 'The issue of the documents', '{"kind":"user","id":"alice"}', 'U')
		`); err != nil {
			t.Fatalf("create issue CORE-50: %v", err)
		}
	})
}

func writeMarkedDocuments(t *testing.T, database *store.Store, documents ...markedDocument) {
	t.Helper()
	ctx := context.Background()
	writeInTx(t, ctx, database.Pool, func(tx pgx.Tx) {
		for _, document := range documents {
			if !document.gone {
				if _, err := tx.Exec(ctx, `
					insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by)
					values ($1::uuid, nullif($2, ''), 'CORE', $3, $3, 'doc', '{"kind":"user","id":"alice"}')
				`, document.id, document.issue, "marked-"+document.id[len(document.id)-4:]); err != nil {
					t.Fatalf("create the document %s: %v", document.id, err)
				}
			}
			writeExcerptState(t, tx, document.id, document.state)
		}
	})
}

func freshnessRows(t *testing.T, q store.Queryer) map[string]string {
	t.Helper()
	rows, err := q.Query(context.Background(), `
		select artifact_id::text, version || ' (xmin ' || xmin::text || ')' from reference_excerpt_freshness`)
	if err != nil {
		t.Fatalf("read the excerpt freshness: %v", err)
	}
	defer rows.Close()
	read := make(map[string]string)
	for rows.Next() {
		var document, row string
		if err := rows.Scan(&document, &row); err != nil {
			t.Fatalf("scan the excerpt freshness: %v", err)
		}
		read[document] = row
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the excerpt freshness: %v", err)
	}
	return read
}

func citingDocuments(ctx context.Context, q store.Queryer, toKind, toID string) ([]string, error) {
	rows, err := q.Query(ctx, `
		select distinct from_id from refs where to_kind = $1 and to_id = $2 and from_kind = 'artifact'
	`, toKind, toID)
	if err != nil {
		return nil, fmt.Errorf("read the documents citing %s/%s: %w", toKind, toID, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func storedExcerptsOfEveryCitingDocument(ctx context.Context, q store.Queryer, who model.Actor, toKind, toID string) (map[string]model.GraphExcerpt, error) {
	documents, err := citingDocuments(ctx, q, toKind, toID)
	if err != nil {
		return nil, err
	}
	return StoredExcerptsOf(ctx, q, who, toKind, toID, documents)
}

func storedExcerptsOf(t *testing.T, q store.Queryer, mains bool, target string) map[string]model.GraphExcerpt {
	t.Helper()
	read := storedExcerptsOfEveryCitingDocument
	if mains {
		read = mainStoredExcerpts
	}
	stored, err := read(context.Background(), q, model.Actor{}, "issue", target)
	if err != nil {
		t.Fatalf("read the stored excerpts of %s: %v", target, err)
	}
	return stored
}
