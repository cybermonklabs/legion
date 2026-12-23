package store

import (
	"context"
	"testing"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/store/searchtest"
)

// A document's row is read by every lexeme of its document_search vector (INFRA-7142's RT1, check
// c-table-writes), also where that vector fits under Postgres's 1 MB limit only without the
// document's name and slug beside it. Today's arm finds such a document by every word of its
// latest version, since document_search holds the whole vector of that version's markdown; the
// row must find it by the same words, so that search does not lose them when INFRA-5537 moves
// the arm onto the table. The row holds an empty search, and is read by its version's vector
// (SearchItemVector).
//
// The markdown is the most distinct words whose vector fits under the limit on its own, so the
// name's and the slug's lexemes take the vector of the two together past it. Both writers of the
// table read the item through one source, so the worker's batch and the fill each make the row
// here, and each must keep the whole vector.
//
// Negative control: the precondition below asserts that the name and slug's vector and the
// markdown's vector together raise 54000, so the document does stand at the limit; and the
// markdown's vector alone fits, since document_search holds it whole.
func TestSearchTableKeepsADocumentsWholeVectorBesideItsName(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openMigratedTestStore(t, latestVersion)
	seedSearchItemsProject(t, store)

	fits := func(statement string, args ...any) bool {
		t.Helper()
		_, err := store.Pool.Exec(ctx, statement, args...)
		switch {
		case err == nil:
			return true
		case ReadSQLState(err).Is(pgerrcode.ProgramLimitExceeded):
			return false
		}
		t.Fatalf("make a vector: %v", err)
		return false
	}
	markdownFits := func(words int) bool {
		return fits(`select to_tsvector('english', search_document_text($1))`, searchtest.DistinctWords(words, "\n"))
	}
	// The most distinct words whose vector fits alone: 120,000 do not (TestSearchTableReadsTextAsTodaysVectors).
	low, high := 1, 120_000
	if !markdownFits(low) || markdownFits(high) {
		t.Fatalf("the search for the limit starts from %d words that fit and %d that do not", low, high)
	}
	for high-low > 1 {
		middle := (low + high) / 2
		if markdownFits(middle) {
			low = middle
		} else {
			high = middle
		}
	}
	markdown := searchtest.DistinctWords(low, "\n")
	const name, slug = "Zulu_Yankee_Xray_Whiskey_Victor", "zulu-yankee-xray-whiskey-victor"
	if fits(`select to_tsvector('english', search_text($1) || ' ' || search_text($2)) || to_tsvector('english', search_document_text($3))`,
		name, slug, markdown) {
		t.Fatalf("the name and slug's vector and the markdown's of %d words fit together; the document must stand at the limit", low)
	}

	document := seedSearchItemsRow(t, store, "the document at the limit", `
		insert into artifacts (project_key, slug, name, kind, created_by)
		values ('SRCH', $1, $2, 'doc', $3) returning id::text`, slug, name, searchItemsAlice)
	seedSearchItemsVersion(t, store, document, 1, markdown)

	missing := func(writer string) {
		t.Helper()
		var whole, missed, row int
		if err := store.Pool.QueryRow(ctx, `
			select length(d.search),
			       cardinality(array(select unnest(tsvector_to_array(d.search))
			                         except select unnest(tsvector_to_array(`+SearchItemVector("s")+`)))),
			       length(`+SearchItemVector("s")+`)
			  from document_search d
			  join search_items s on s.kind = 'document' and s.id = d.artifact_id::text
			 where d.artifact_id = $1`, document).Scan(&whole, &missed, &row); err != nil {
			t.Fatalf("compare the document's vectors after the %s: %v", writer, err)
		}
		if missed != 0 {
			t.Errorf("after the %s the document's row holds %d lexemes and misses %d of the %d of its document_search vector, want none missed",
				writer, row, missed, whole)
		}
	}

	drainSearchItems(t, store)
	missing("worker's batch")

	restartSearchItemsFill(t, store)
	if _, err := store.FillSearchItems(ctx); err != nil {
		t.Fatalf("fill the search table: %v", err)
	}
	missing("fill")
}
