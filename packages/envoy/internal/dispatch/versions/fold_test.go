package versions_test

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func noSpecs(context.Context, pgx.Tx, string, []int) error { return nil }

func foldOnce(t *testing.T, db *store.Store, limits versions.FoldLimits) versions.FoldReport {
	t.Helper()
	report, err := versions.Fold(t.Context(), db.Pool, docs.TryLockDocumentRoom, noSpecs, limits, passLogger(t))
	if err != nil {
		t.Fatalf("versions.Fold: %v", err)
	}
	return report
}

func foldToTheEnd(t *testing.T, db *store.Store) {
	t.Helper()
	for range 1000 {
		report := foldOnce(t, db, versions.DefaultFoldLimits)
		if report.Failed > 0 {
			t.Fatalf("a fold failed %v", report.FailedArtifacts)
		}
		if report.Left == 0 {
			return
		}
	}
	t.Fatal("the fold still has versions to look at after 1000 calls")
}

func wordsRead(t *testing.T, db *store.Store, artifactID, search string) map[int]string {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select v.number, coalesce((`+search+`)::text, 'null') from artifact_versions v where v.artifact_id = $1::uuid`, artifactID)
	if err != nil {
		t.Fatalf("read the words of each version: %v", err)
	}
	read := map[int]string{}
	var number int
	var words string
	if _, err := pgx.ForEachRow(rows, []any{&number, &words}, func() error { read[number] = words; return nil }); err != nil {
		t.Fatalf("read the words of each version: %v", err)
	}
	return read
}

func foldedNumbers(t *testing.T, db *store.Store, artifactID string) []int {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), `select v.number from artifact_versions v where v.artifact_id = $1::uuid and `+versions.IsFolded("v")+` order by v.number`, artifactID)
	if err != nil {
		t.Fatalf("read which versions are folded: %v", err)
	}
	numbers, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatalf("read which versions are folded: %v", err)
	}
	return numbers
}

func upTo(last int) []int {
	var numbers []int
	for number := 1; number <= last; number++ {
		numbers = append(numbers, number)
	}
	return numbers
}

func requireSameWords(t *testing.T, before, after map[int]string) {
	t.Helper()
	for _, number := range slices.Sorted(maps.Keys(before)) {
		if before[number] != after[number] {
			t.Errorf("version %d reads the words %.300q, want the stored %.300q", number, after[number], before[number])
		}
	}
}

func seedOldVersions(t *testing.T, db *store.Store, slug string, old int) string {
	t.Helper()
	id := seedDocument(t, db, "FLD", "FLD-1", 1, slug)
	texts := make([]string, old+1)
	for i := range texts {
		texts[i] = fmt.Sprintf("# Rope\n\nThe %s rope holds version%d fast.\n\n%s\n\nIt ends after %d turns.\n", slug, i, strings.Repeat("Coil it down by the mast. ", 40), i/3)
	}
	writeVersions(t, db, id, texts)
	return id
}

func TestAFoldedDocumentGivesEachVersionsWordsBack(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	type document struct {
		old, folded int
		id          string
		before      map[int]string
	}
	documents := []*document{{old: 0}, {old: 20}, {old: 99}, {old: 100, folded: 100}, {old: 101, folded: 100}, {old: 119, folded: 100}, {old: 120, folded: 120}, {old: 250, folded: 240}}
	for _, document := range documents {
		document.id = seedOldVersions(t, db, fmt.Sprintf("old-%d", document.old), document.old)
		document.before = wordsRead(t, db, document.id, "v.search")
	}
	foldToTheEnd(t, db)
	for _, document := range documents {
		if folded := foldedNumbers(t, db, document.id); !slices.Equal(folded, upTo(document.folded)) {
			t.Errorf("of a document with %d old versions these are folded: %v, want 1 to %d", document.old, folded, document.folded)
		}
		requireSameWords(t, document.before, wordsRead(t, db, document.id, versions.SearchOf("v")))
	}
}

func TestAFoldKeepsEachKindOfList(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	id := seedOldVersions(t, db, "kinds", 120)
	lists := []string{
		`''`,
		`'''rope'':1'`,
		`'''folded'':1'`,
		`'''folded'':1 ''rope'':2'`,
		`'''rope'':1A,2B,3C,4D ''sail'':2A,3A'`,
		`'''last'':16383 ''rope'':16382'`,
		`'''last'':16383A ''other'':16383B ''rope'':1'`,
		`'''it''''s'':1 ''back\\slash'':2 ''sp ace'':3 ''colon:1,2'':4 ''"quoted"'':5 ''комната'':6 ''* & | !'':7'`,
		`(select string_agg('''w' || i || ''':' || least(i, 16383) || (array['A', 'B', 'C', 'D'])[1 + i % 4], ' ')::tsvector from generate_series(1, 20000) i)`,
		`(select ('''often'':' || string_agg(i::text, ','))::tsvector from generate_series(1, 256) i)`,
	}
	var writes []string
	for number := 1; number <= 120; number++ {
		list := lists[number%len(lists)]
		if strings.HasPrefix(list, "'") {
			list += "::tsvector"
		}
		writes = append(writes, fmt.Sprintf(`update artifact_versions set search = %s where artifact_id = '%s' and number = %d`, list, id, number))
	}
	storetest.PastTheTriggers(t, db, "store each kind of list", writes...)
	before := wordsRead(t, db, id, "v.search")
	requireSameWords(t, before, wordsRead(t, db, id, versions.SearchOf("v")))
	foldToTheEnd(t, db)
	if folded := foldedNumbers(t, db, id); !slices.Equal(folded, upTo(120)) {
		t.Errorf("these versions are folded: %v, want 1 to 120", folded)
	}
	requireSameWords(t, before, wordsRead(t, db, id, versions.SearchOf("v")))
}

func TestAnUnfoldedVersionsWordsAreReadWithoutACall(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	rows, err := db.Pool.Query(t.Context(), `explain (verbose, costs off) select `+versions.SearchOf("v")+` from artifact_versions v`)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	plan := strings.Join(lines, "\n")
	t.Log(plan)
	if !strings.Contains(plan, "CASE WHEN") || strings.Contains(plan, "artifact_version_search(") {
		t.Errorf("the plan calls artifact_version_search for each version, want its expression in place:\n%s", plan)
	}
}
