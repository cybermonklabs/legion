//go:build testhooks

package search_test

import (
	"maps"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const documentsOfManyVersions = `
	with document as (
		insert into artifacts (project_key, subject_project, slug, name, kind, created_by, created_at)
		select $1::text, $1::text, 'kept-' || g, 'kept.md', 'doc', '{"kind":"user","id":"alice"}', $4::timestamptz from generate_series(1, $2::int) g
		returning id
	), version as (
		insert into artifact_versions (artifact_id, number, markdown, search, project_key, created_at)
		select document.id, n, 'The capstan lies aft.', document_version_words('The capstan lies aft.'), $1::text, $4::timestamptz + n * interval '1 second'
		from document cross join generate_series(1, $3::int) n
		returning artifact_id, number, search, created_at
	)
	insert into document_search (artifact_id, number, search, project_key, created_at)
	select artifact_id, number, search, $1::text, created_at from version where number = $3::int`

const newerVersions = `
	with version as (
		insert into artifact_versions (artifact_id, number, markdown, search, project_key, created_at)
		select newest.artifact_id, newest.number + g, newest.markdown, newest.search, newest.project_key, $3::timestamptz + (newest.number + g) * interval '1 microsecond'
		from (select * from artifact_versions where artifact_id = $1::uuid order by number desc limit 1) newest cross join generate_series(1, $2::int) g
		returning artifact_id, number, created_at
	)
	update document_search d set number = version.number, created_at = version.created_at
	from version where d.artifact_id = version.artifact_id and version.number = (select max(number) from version)`

// TestASearchAtACutReadsNoVersionMadeAfterIt: the rows of artifact_versions that a search at a cut reads
// to rank its words, by keywords and by meaning, do not grow with the versions that a document it finds
// got after the cut: 30 more. A count may rise by less than half a group. Beside that document stand 600
// that did not change since, of 30 versions each. So nearly all versions are older than the cut, and they
// have fewer different numbers than the index artifact_versions_number_time has pages: there PostgreSQL
// expects the index on the number alone to be the cheaper one, unless the look-up keeps it from counting
// the numbers.
func TestASearchAtACutReadsNoVersionMadeAfterIt(t *testing.T) {
	t.Parallel()
	statements := &apitest.StatementCounter{}
	w := newSearchAtCutWorldWith(t, testserver.TestServerOptions{Tracer: statements, CutStatementBound: cutRoutedStatementBound}, "ASNV", "Stow the rigging", "The stowage notes.")
	document := apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "rigging.md", "The marlinspike lies aft.\n").ID
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time().Add(time.Millisecond))
	apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, "rigging.md", "The belaying pin lies aft.\n")
	storetest.MakeVersionWords(t, w.database)
	w.Fill(t, cut)
	storetest.PastTheTriggersWithoutTimeout(t, w.database, documentsOfManyVersions, "ASNV", 600, 30, cut.Time().Add(-24*time.Hour))
	const added = 30
	scans := map[string][]string{
		"/api/v1/search/results?" + apitest.Keywords("marlinspike").Encode(): *searchkit.SearchKeywordScanForTest,
		"/api/v1/search/results?" + meaning("marlinspike").Encode():          *searchkit.SearchMeaningScanForTest,
	}
	apitest.RequireNoMoreWork(t, slices.Sorted(maps.Keys(scans)), added/2, func(target string) apitest.RowsRead {
		return searchRowsAtTheCut(t, w, statements, cut, target, searchkit.SearchAsOfPriceOfWordsForTest, scans[target], []string{"document " + document}, "artifact_versions")
	}, func() {
		t.Helper()
		storetest.PastTheTriggersWithoutTimeout(t, w.database, newerVersions, document, added, cut.Time().Add(time.Millisecond))
		if err := testdb.ExecSetupMaintenance(t.Context(), w.database.Pool, `vacuum (analyze)`); err != nil {
			t.Fatal(err)
		}
	})
}

// TestASearchAtACutFindsTheVersionOfTheHighestNumber: a search at a cut finds a document by the words of
// the version with the highest number of those that stood, also where a lower number has a later time. A
// version is dated when its write starts and numbered when the write holds the document, so two writes at
// once can leave such a pair.
func TestASearchAtACutFindsTheVersionOfTheHighestNumber(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASHN", "Coil the lines", "The coiling notes.")
	cut := w.Cut(t)
	w.Fill(t, cut)
	apitest.AwaitDatabasePast(t, w.database, cut.Time().Add(20*time.Millisecond))
	texts := []string{"The grapnel lies aft.", "The fairlead lies aft.", "The belaying pin lies aft."}
	documents := map[string][]time.Duration{
		"unchanged-since":                     {-time.Minute, -time.Minute - 300*time.Microsecond},
		"changed-since":                       {-time.Minute, -time.Minute - 300*time.Microsecond, 10 * time.Millisecond},
		"lower-number-after-the-cut":          {100 * time.Microsecond, -200 * time.Microsecond},
		"lower-number-after-and-changed-then": {100 * time.Microsecond, -200 * time.Microsecond, 10 * time.Millisecond},
	}
	ids := map[string]string{}
	for slug, dated := range documents {
		var id string
		if err := w.database.Pool.QueryRow(t.Context(), `
			insert into artifacts (project_key, slug, name, kind, created_by, created_at)
			values ('ASHN', $1, $1, 'doc', '{"kind":"user","id":"alice"}', $2) returning id::text`, slug, cut.Time().Add(-time.Hour)).Scan(&id); err != nil {
			t.Fatal(err)
		}
		ids[slug] = id
		for earlier, after := range dated {
			apitest.SeedExec(t, w.database, "a version of "+slug, `insert into artifact_versions (artifact_id, number, markdown, created_at) values ($1, $2, $3, $4)`,
				id, earlier+1, texts[earlier], cut.Time().Add(after))
		}
	}
	storetest.MakeVersionWords(t, w.database)

	for mode, words := range map[string]func(string) url.Values{"by keywords": apitest.Keywords, "by meaning": meaning} {
		higher, lower := w.searchAt(t, words("fairlead"), cut), w.searchAt(t, words("grapnel"), cut)
		for slug, id := range ids {
			if higher.hit("document", id) == nil {
				t.Errorf("%s, the search at the cut does not find the document %s by the words of its second version", mode, slug)
			}
			if lower.hit("document", id) != nil {
				t.Errorf("%s, the search at the cut finds the document %s by the words of its first version, though its second stood", mode, slug)
			}
		}
	}
}
