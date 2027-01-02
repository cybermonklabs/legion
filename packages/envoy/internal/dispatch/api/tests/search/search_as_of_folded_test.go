//go:build testhooks

package search_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func insertDocument(t *testing.T, w *searchAtCutWorld, slug string) (id string) {
	t.Helper()
	if err := w.database.Pool.QueryRow(t.Context(), `
		insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
		select key, project_key, $2, $2 || '.md', 'doc', '{"kind":"user","id":"alice"}' from issues where key = $1
		returning id::text`, w.issue, slug).Scan(&id); err != nil {
		t.Fatalf("store the document %s: %v", slug, err)
	}
	return id
}

func saveVersions(t *testing.T, database *store.Store, artifactID string, first, last int, text func(number int) string) {
	t.Helper()
	for number := first; number <= last; number++ {
		statement, args, err := versions.Insert(versions.InsertParams{
			Columns: "artifact_id, number, authors", Values: "$1::uuid, $2, '[]'", Args: []any{artifactID, number},
			Markdown: text(number), SchemaVersion: 1,
		})
		if err != nil {
			t.Fatal(err)
		}
		apitest.SeedExec(t, database, fmt.Sprintf("save version %d", number), statement, args...)
	}
}

func foldEveryDocument(t *testing.T, database *store.Store) (folded int) {
	t.Helper()
	for {
		report, err := versions.Fold(t.Context(), database.Pool, docs.TryLockDocumentRoom, textversions.HoldFoldedSpecs, versions.DefaultFoldLimits, apitest.TestServerLogger(t))
		if err != nil || report.Failed > 0 {
			t.Fatalf("fold: %+v, %v", report, err)
		}
		folded += report.Versions
		if report.Left == 0 {
			return folded
		}
		if report.Versions == 0 {
			t.Fatalf("a fold moved no version, and %d are left", report.Left)
		}
	}
}

func foldedWorld(t *testing.T) (w *searchAtCutWorld, cuts []asof.Cut) {
	t.Helper()
	w = newSearchAtCutWorld(t, "FOLD", "Stow the anchor", "The anchor notes.")
	var knots strings.Builder
	for knot := range 300 {
		fmt.Fprintf(&knots, "knot%d ", knot)
	}
	texts := map[string]func(number int) string{
		"often": func(number int) string {
			return fmt.Sprintf("# Often\n\n%sThe sextant came in version%d.\n", strings.Repeat("The marlinspike lies aft. ", 1+number%5), number)
		},
		"long": func(number int) string {
			return fmt.Sprintf("# Long\n\nA marlinspike for turn%d.\n\n%s\n\n%s\n", number, strings.Repeat("Coil the rope down by the mast and make it fast. ", 200), knots.String())
		},
		"apart": func(number int) string {
			lies := "lies"
			if number > 60 {
				lies = "once lay"
			}
			return fmt.Sprintf("# Apart\n\nThe marlinspike %s forward, turn%d.\n", lies, number)
		},
		"gone": func(number int) string {
			if number > 30 {
				return fmt.Sprintf("# Gone\n\nThe belaying pin lies below, turn%d.\n", number)
			}
			return fmt.Sprintf("# Gone\n\nIt's the captain's marlinspike, e.g. back\\slash and 3.14, turn%d.\n", number)
		},
	}
	ids, saved := map[string]string{}, 0
	for name := range texts {
		ids[name] = insertDocument(t, w, name)
	}
	for _, last := range []int{17, 45, 100, 121} {
		for name, text := range texts {
			saveVersions(t, w.database, ids[name], saved+1, last, text)
		}
		saved = last
		cut := w.Cut(t)
		apitest.AwaitDatabasePast(t, w.database, cut.Time())
		cuts = append(cuts, cut)
	}
	storetest.MakeVersionWords(t, w.database)
	w.Fill(t, cuts[len(cuts)-1])
	return w, cuts
}

// TestASearchAtACutFindsTheSameInFoldedVersions asks for the answer as its reader gets it: the rows with their
// ranks, their order and the total.
func TestASearchAtACutFindsTheSameInFoldedVersions(t *testing.T) {
	t.Parallel()
	w, cuts := foldedWorld(t)
	in := func(query url.Values) url.Values { query.Set("project", "FOLD"); return query }
	searches := map[string]url.Values{
		"a word":                       apitest.Keywords("marlinspike"),
		"a word in the project":        in(apitest.Keywords("marlinspike")),
		"two words":                    apitest.Keywords("marlinspike forward"),
		"either word":                  apitest.Keywords("sextant or belaying"),
		"a phrase":                     apitest.Keywords(`"marlinspike lies"`),
		"a phrase in the project":      in(apitest.Keywords(`"marlinspike lies aft"`)),
		"a word and one to leave out":  apitest.Keywords("marlinspike -forward"),
		"only a word to leave out":     apitest.Keywords("the -sextant"),
		"the beginning of a word":      apitest.Keywords("marlin"),
		"the beginning with a star":    apitest.Keywords("marlin*"),
		"a word of one version":        apitest.Keywords("turn40"),
		"a number and an apostrophe":   apitest.Keywords("captain's 3.14"),
		"a word with a backslash":      apitest.Keywords(`back\slash`),
		"a word that no document has":  apitest.Keywords("barnacle"),
		"a word of a version replaced": apitest.Keywords("captain"),
	}
	answers := func() map[string]any {
		found := map[string]any{}
		for index, cut := range cuts {
			for name, query := range searches {
				raw := w.searchAt(t, query, cut).raw
				found[fmt.Sprintf("%s at cut %d", name, index+1)] = []any{raw["results"], raw["total"]}
			}
		}
		return found
	}
	before := answers()
	if folded := foldEveryDocument(t, w.database); folded != 4*120 {
		t.Fatalf("%d versions are folded, want the 120 old ones of each of 4 documents", folded)
	}
	after := answers()
	found, ordered := 0, 0
	for _, name := range slices.Sorted(maps.Keys(before)) {
		if !reflect.DeepEqual(before[name], after[name]) {
			t.Errorf("once the old versions are folded, the search for %s answers\n%v\nwant\n%v", name, after[name], before[name])
		}
		if results, _ := before[name].([]any)[0].([]any); len(results) > 0 {
			found++
			if len(results) > 1 {
				ordered++
			}
		}
	}
	if found < 2*len(cuts) || ordered < 2*len(cuts) {
		t.Errorf("of %d searches only %d find anything and only %d find more than one thing, so they compare little", len(before), found, ordered)
	}
}

func TestASearchAtACutThatNeedsALostRowOfASectionFailsUntilItIsUnfolded(t *testing.T) {
	t.Parallel()
	w, cuts := foldedWorld(t)
	query, cut := apitest.Keywords("marlinspike"), cuts[0]
	answer := func() []any {
		t.Helper()
		raw := w.searchAt(t, query, cut).raw
		return []any{raw["results"], raw["total"]}
	}
	before := answer()
	foldEveryDocument(t, w.database)
	var document string
	if err := w.database.Pool.QueryRow(t.Context(), `
		delete from artifact_version_sections s using artifacts a
		 where a.id = s.artifact_id and a.slug = 'long' and s.section = 1
		   and tsvector_to_array(document_version_words('marlinspike')) <@ s.words
		returning a.id::text`).Scan(&document); err != nil {
		t.Fatalf("take a row from the section that holds the version at the cut: %v", err)
	}
	target := testserver.WithAsOf(t, "/api/v1/search/results?"+query.Encode(), cut)
	if broken := apitest.DispatchRequest(t, w.handler, http.MethodGet, target, nil, "alice"); broken.Code != http.StatusInternalServerError {
		t.Errorf("without the row that holds the word of one version, GET %s answers %d %s, want 500", target, broken.Code, broken.Body)
	}
	var unfolded int
	if err := w.database.Pool.QueryRow(t.Context(), `select artifact_version_unfold($1::uuid, 1)`, document).Scan(&unfolded); err != nil || unfolded != 20 {
		t.Fatalf("artifact_version_unfold answers %d, %v; want the 20 versions of the section", unfolded, err)
	}
	if after := answer(); !reflect.DeepEqual(after, before) {
		t.Errorf("once the section is unfolded, the search answers\n%v\nwant\n%v", after, before)
	}
}
