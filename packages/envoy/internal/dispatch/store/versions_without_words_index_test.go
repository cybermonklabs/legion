package store

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/explaintest"
)

func TestTheVersionsWithoutWordsAreReadOldestFirstByTheirIndexAlone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	seedPrimaryDocument(t, database, "DEM-1", "has its words", "is kept as a difference", "waits longest", "waits")
	makeVersionWords(t, database)
	execFixture(t, ctx, database, "seed a file, which has no words", `
		with file as (
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ('DEM-1', 'DEM', 'image-png', 'image.png', 'image', '{"kind":"user","id":"alice"}')
			returning id
		)
		insert into artifact_versions (artifact_id, number, content, mime, size, authors)
		select id, 1, '\x89504e47'::bytea, 'image/png', 4, '[]' from file`)
	withoutTriggers(t, ctx, database,
		`update artifact_versions set search = null where number > 1`,
		`update artifact_versions set markdown = null where number = 2`,
		`update artifact_versions set created_at = now() - interval '1 minute' where number = 2`,
		`update artifact_versions set created_at = now() - interval '2 minutes' where number = 3`)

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

// TestTheVersionsWithoutWordsAreCountedByTheirIndexAmongManyOthers: three of ten stored versions have no words, because
// they are files, and seven of ten have no type, because they are documents, but hardly any has neither. PostgreSQL takes
// the two for independent and expects a fifth of the table where a few versions wait. The count must read those few alone,
// since the step that makes the words asks for it all the time. An index can keep for a while the entry of a version from
// before it got its words, so the count may meet a few entries more.
//
// A count of them all reads the whole table here, as it does in a large one. That takes a few rows to a page, in no order
// of time, or the index costs less than the table even for a fifth of it. And it takes so many rows that a fifth of them
// is far more than a thousand, or the limit saves nothing.
//
// The count stops after the oldest thousand. The versions that the caller leaves out must not fill them up: with more than
// a thousand of those, it still says that others wait.
func TestTheVersionsWithoutWordsAreCountedByTheirIndexAmongManyOthers(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStore(t)
	const stored, failed, bytes, fewEntries = 20_000, 1100, 1250, 10
	document := seedPrimaryDocument(t, database, "DEM-1", "has its words")
	makeVersionWords(t, database)
	execFixture(t, ctx, database, "seed a file", `insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		values ('DEM-1', 'DEM', 'image-png', 'image.png', 'image', '{"kind":"user","id":"alice"}')`)
	withoutTriggers(t, ctx, database, fmt.Sprintf(`
		insert into artifact_versions (artifact_id, number, content, mime, size, authors, created_at)
		select a.id, n, convert_to(rpad('', %d, 'x'), 'UTF8'), 'image/png', %d, '[]', now() - n * interval '1 second'
		  from artifacts a cross join generate_series(1, %d) n where a.slug = 'image-png' order by md5(n::text)`, bytes, bytes, stored*3/10), fmt.Sprintf(`
		insert into artifact_versions (artifact_id, number, markdown, search, size, authors, created_at)
		select '%s', n, rpad('The marlinspike lies aft.', %d, ' .'), to_tsvector('english', 'The marlinspike lies aft.'), %d, '[]', now() - n * interval '1 second'
		  from generate_series(2, %d) n order by md5(n::text)`, document, bytes, bytes, stored*7/10),
		fmt.Sprintf(`update artifact_versions set search = null where artifact_id = '%s' and number in (30, 20, 10)`, document),
		`analyze artifact_versions`)

	beside := versionID(t, database, document, 30)
	waiting, err := database.VersionsWithoutWords(ctx, beside)
	if err != nil {
		t.Fatal(err)
	}
	if waiting.Versions != 3 || waiting.Others != 2 || waiting.Bytes != 3*bytes {
		t.Errorf("the versions without words read %+v, want three, two beside the one left out, and the bytes of the three", waiting)
	}
	plan := explaintest.AnalyzedPlanUnder(t, ctx, database.Pool, versionsWithoutWordsQuery, nil, []string{beside})
	for _, node := range explaintest.Nodes(t, plan) {
		if handled := explaintest.RowsHandled([]explaintest.Node{node}); handled > fewEntries {
			t.Errorf("%s handles %.0f of the %d stored versions, over %d, where three wait\n%s", node, handled, stored, fewEntries, explaintest.Outline(t, plan))
		}
	}

	withoutTriggers(t, ctx, database, fmt.Sprintf(`update artifact_versions set search = null where artifact_id = '%s' and number > %d`, document, stored*7/10-failed-1))
	rows, err := database.Pool.Query(ctx, `select id::text from artifact_versions where artifact_id = $1::uuid and number > $2`, document, stored*7/10-failed)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if waiting, err = database.VersionsWithoutWords(ctx, left...); err != nil {
		t.Fatal(err)
	}
	if waiting.Others != 4 || waiting.Versions != failed+4 {
		t.Errorf("with %d versions left out the count is %+v, want the four others too", len(left), waiting)
	}
	if waiting, err = database.VersionsWithoutWords(ctx); err != nil {
		t.Fatal(err)
	}
	if waiting.Others != 1000 || waiting.Versions != 1000 {
		t.Errorf("where %d versions wait the count is %+v, want the oldest thousand alone", failed+4, waiting)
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
