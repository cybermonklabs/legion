package docs

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type versionTargetReads struct {
	pgx.Tx
	reads int
}

func (q *versionTargetReads) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if strings.Contains(sql, "select to_kind, to_id from refs where from_kind = $1 and from_id = $2") {
		q.reads++
	}
	return q.Tx.Query(ctx, sql, args...)
}

func TestAVersionIndexReusesTheTargetsItsMentionPlanRead(t *testing.T) {
	t.Parallel()
	fixture := newVersionIndexFixture(t, 4<<10)
	rendered := versionIndexRendering(t, fixture.rendered.markdown+"\nSee dispatch://DOC-1.\n")
	if _, err := fixture.database.Pool.Exec(t.Context(), `update artifact_versions set markdown = $2 where artifact_id = $1 and number = 2`, fixture.artifactID, rendered.markdown); err != nil {
		t.Fatal(err)
	}
	tx, err := fixture.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	counted := &versionTargetReads{Tx: tx}
	queued, ledger := queueWrites(t.Context(), counted)
	if _, _, err := fixture.service.indexDocument(queued, counted, fixture.artifactID, 2, fixture.versionAt, rendered.markdown, rendered, nil, false); err != nil {
		t.Fatal(err)
	}
	if counted.reads != 1 {
		t.Fatalf("version index read its held targets %d times, want once", counted.reads)
	}
	if err := ledger.writes.Send(queued); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(t.Context(), `select to_kind || ':' || to_id from refs where from_kind = 'artifact' and from_id = $1 order by to_kind, to_id`, fixture.artifactID)
	if err != nil {
		t.Fatal(err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(found, []string{"issue:DOC-1"}) {
		t.Fatalf("indexed targets = %v, want issue:DOC-1", found)
	}
}

func TestAVersionIndexFindsANewIssueInAnUntouchedUnlinkedBlock(t *testing.T) {
	t.Parallel()
	fixture := newVersionIndexFixture(t, 4<<10)
	third := versionIndexRendering(t, fixture.rendered.markdown+"\nUnchanged awaits DOC-120.\n")
	fixture.versionAt = fixture.writeVersion(t, 3, third.markdown)
	if err := fixture.index(t.Context(), 3, third, func(tx pgx.Tx) error { return tx.Commit(t.Context()) }); err != nil {
		t.Fatal(err)
	}
	var before int
	if err := fixture.database.Pool.QueryRow(t.Context(), `select count(*) from refs where from_kind = 'artifact' and from_id = $1 and to_kind = 'issue' and to_id = 'DOC-120'`, fixture.artifactID).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if before != 0 {
		t.Fatal("the unresolved issue already has a reference")
	}
	if _, err := fixture.database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ('DOC-120', 'DOC', 120, 'Created later', '{"kind":"user","id":"alice"}', 'V')
	`); err != nil {
		t.Fatal(err)
	}
	if strings.Count(third.markdown, "Paragraph 0 holds") != 1 {
		t.Fatal("the fixture does not hold the paragraph to change")
	}
	fourth := versionIndexRendering(t, strings.Replace(third.markdown, "Paragraph 0 holds", "Paragraph 0 follows", 1))
	fixture.versionAt = fixture.writeVersion(t, 4, fourth.markdown)
	id := third.offsets[len(third.offsets)-1].ID
	if fourth.offsets[len(fourth.offsets)-1].ID != id {
		t.Fatal("the unchanged mention block changed id")
	}
	tx, err := fixture.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	queued, ledger := queueWrites(t.Context(), tx)
	if _, _, err := fixture.service.indexDocument(queued, tx, fixture.artifactID, 4, fixture.versionAt, fourth.markdown, fourth, nil, false); err != nil {
		t.Fatal(err)
	}
	if err := ledger.writes.Send(queued); err != nil {
		t.Fatal(err)
	}
	var refs, links, changed int
	if err := tx.QueryRow(t.Context(), `
		select
			(select count(*) from refs where from_kind = 'artifact' and from_id = $1::text and to_kind = 'issue' and to_id = 'DOC-120'),
			(select count(*) from block_refs where artifact_id = $1::uuid and block_id = $2 and to_kind = 'issue' and to_id = 'DOC-120'),
			(select changed_version from document_blocks where artifact_id = $1::uuid and block_id = $2)
	`, fixture.artifactID, id).Scan(&refs, &links, &changed); err != nil {
		t.Fatal(err)
	}
	if refs != 1 || links != 1 || changed != 3 {
		t.Fatalf("new issue in untouched block: document refs %d, block links %d, changed at %d; want 1, 1, 3", refs, links, changed)
	}
}
