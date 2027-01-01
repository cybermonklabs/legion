package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestTheVersionsWithoutWordsAreReadOldestFirstByTheirIndexAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	document := seedPrimaryDocument(t, database, "DEM-1", "has its words", "is kept as a difference", "waits longest", "waits")
	makeVersionWords(t, database)
	execFixture(t, ctx, database, "seed a file, which has no words", `
		with file as (
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('DEM-1', 'DEM', 'image-png', 'image.png', 'image', '{"kind":"user","id":"alice"}')
			returning id
		)
		insert into artifact_versions (artifact_id, number, content, mime, size, authors)
		select id, 1, '\x89504e47'::bytea, 'image/png', 4, '[]' from file`)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`set local session_replication_role = replica`,
			`update artifact_versions set search = null where number > 1`,
			`update artifact_versions set markdown = null where number = 2`,
			`update artifact_versions set created_at = now() - interval '1 minute' where number = 2`,
			`update artifact_versions set created_at = now() - interval '2 minutes' where number = 3`,
		} {
			if _, err := tx.Exec(ctx, statement); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("take the words of three versions of %s out: %v", document, err)
	}

	const waiting = `select number from artifact_versions where search is null and mime is null order by created_at`
	if got, want := readVersionNumbers(t, ctx, database, waiting), []int{3, 2, 4}; !slices.Equal(got, want) {
		t.Fatalf("the versions without words are %v, want %v", got, want)
	}
	plan, _ := explaintest.AnalyzedPlan(t, ctx, database.Pool, waiting)
	reads := explaintest.ScanReads(t, plan)
	if len(reads) != 1 || reads[0].Node.Index != "artifact_versions_without_words" || reads[0].RowsRead != 3 {
		t.Fatalf("the versions without words are read by %v, want the three of them by artifact_versions_without_words alone", reads)
	}
}

func readVersionNumbers(t *testing.T, ctx context.Context, database *Store, statement string) []int {
	t.Helper()
	rows, err := database.Pool.Query(ctx, statement)
	if err != nil {
		t.Fatalf("read the versions without words: %v", err)
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("read the versions without words: %v", err)
	}
	return numbers
}
