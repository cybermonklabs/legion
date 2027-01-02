//go:build testhooks

package search_test

import (
	"crypto/sha256"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

func pastTheTriggers(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		for _, statement := range append([]string{`set local session_replication_role = replica`}, statements...) {
			if _, err := tx.Exec(t.Context(), statement); err != nil {
				return fmt.Errorf("%s: %w", statement, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("write past the triggers: %v", err)
	}
}

func takeEveryVersionsWordsOut(t *testing.T, database *store.Store) {
	t.Helper()
	pastTheTriggers(t, database, `update artifact_versions set search = null`, `update document_search set search = null`)
}

func TestASearchAtACutAnswersTheSameWhereVersionsStandWithoutTheirWords(t *testing.T) {
	t.Parallel()
	w := newSearchAtCutWorld(t, "ASMW", "Stow the marlinspike", "The marlinspike notes.")
	upload := func(name, text string) string {
		t.Helper()
		return apitest.AsOfUpload(t, w.handler, "/api/v1/issues/"+w.issue, name, text).ID
	}
	stands := upload("stands.md", "# Stands\n\nThe marlinspike lies aft, and the marlinspike is sharp.\n")
	changed := upload("changed.md", "# Changed\n\nThe marlinspike lies forward.\n")
	upload("kept.md", "# Kept\n\nThe sextant lies aft.\n")
	const keptText = "# Kept\n\nA marlinspike lies below, beside a second marlinspike and a third marlinspike.\n"
	kept := upload("kept.md", keptText)
	cut := w.Cut(t)
	apitest.AwaitDatabasePast(t, w.database, cut.Time())
	upload("changed.md", "# Changed\n\nThe belaying pin lies forward.\n")
	const keptNow = "# Kept\n\nThe belaying pin lies below.\n"
	upload("kept.md", keptNow)
	later := upload("later.md", "# Later\n\nThe marlinspike came later.\n")
	w.Fill(t, cut)

	var keptVersion string
	if err := w.database.Pool.QueryRow(t.Context(), `select id::text from artifact_versions where artifact_id = $1 and number = 2`, kept).Scan(&keptVersion); err != nil {
		t.Fatalf("read the version at the cut: %v", err)
	}
	sum := sha256.Sum256([]byte(keptText))
	apitest.SeedExec(t, w.database, "keep the version at the cut as a difference", versions.DemoteStatement,
		keptVersion, 3, string(versions.Encode(keptNow, keptText)), sum[:], len(keptText))

	with := func(query url.Values, name, value string) url.Values {
		query.Set(name, value)
		return query
	}
	searches := map[string]url.Values{
		"a word":                       apitest.Keywords("marlinspike"),
		"a word by meaning":            meaning("marlinspike"),
		"a word in the project":        with(apitest.Keywords("marlinspike"), "project", "ASMW"),
		"a phrase":                     apitest.Keywords(`"marlinspike lies"`),
		"a phrase in the project":      with(apitest.Keywords(`"marlinspike lies"`), "project", "ASMW"),
		"a word and one to leave out":  apitest.Keywords("marlinspike -forward"),
		"only a word to leave out":     apitest.Keywords("the -sextant"),
		"a word under a status":        with(apitest.Keywords("marlinspike"), "status", "triage"),
		"a word under another status":  with(apitest.Keywords("marlinspike"), "status", "icebox"),
		"a word of an author":          with(apitest.Keywords("marlinspike"), "author", "bob"),
		"a word that came later":       apitest.Keywords("belaying"),
		"a word since after the cut":   with(apitest.Keywords("marlinspike"), "updated_since", cut.Time().AddDate(0, 0, 1).Format(time.RFC3339)),
		"a word since before the cut":  with(apitest.Keywords("marlinspike"), "updated_since", cut.Time().AddDate(0, 0, -1).Format(time.RFC3339)),
		"a word of documents alone":    with(apitest.Keywords("marlinspike"), "kind", "document"),
		"a word of a version replaced": apitest.Keywords("sextant"),
	}
	names := slices.Sorted(maps.Keys(searches))
	targets := make([]string, len(names))
	for index, name := range names {
		targets[index] = testserver.WithAsOf(t, "/api/v1/search/results?"+searches[name].Encode(), cut)
	}
	// Two at a time stay within the connections of one test, as in
	// TestAMoveOfAProjectsVectorsShowsOnlyToItsReaders. Only one of these searches asks for meaning, so
	// none finds the server's places for that taken.
	const searchesAtOnce = 2
	answers := func() map[string]any {
		t.Helper()
		responses := make([]*httptest.ResponseRecorder, len(names))
		var searching sync.WaitGroup
		for first := range searchesAtOnce {
			searching.Go(func() {
				for index := first; index < len(names); index += searchesAtOnce {
					responses[index] = apitest.DispatchRequest(t, w.handler, http.MethodGet, targets[index], nil, "alice")
				}
			})
		}
		searching.Wait()
		found := map[string]any{}
		for index, name := range names {
			found[name] = answerAtCut(t, targets[index], cut, responses[index]).raw["results"]
		}
		return found
	}
	documents := func(when string) []string {
		t.Helper()
		var found []string
		answer := w.searchAt(t, apitest.Keywords("marlinspike"), cut)
		for _, id := range []string{stands, changed, kept, w.spec, later} {
			if answer.hit("document", id) != nil {
				found = append(found, id)
			}
		}
		return found
	}
	before, all := answers(), []string{stands, changed, kept, w.spec}
	if found := documents("with every word stored"); !slices.Equal(found, all) {
		t.Fatalf("with every word stored, the search at the cut finds the documents %v, want %v", found, all)
	}
	requireSame := func(when string) {
		t.Helper()
		for name, now := range answers() {
			if !reflect.DeepEqual(now, before[name]) {
				t.Errorf("%s, the search at the cut for %s answers\n%v\nwant, as with every word stored,\n%v", when, name, now, before[name])
			}
		}
	}
	takeEveryVersionsWordsOut(t, w.database)
	requireSame("where no version has its words")
	for {
		filled, err := w.database.FillVersionWords(t.Context())
		if err != nil {
			t.Fatalf("FillVersionWords: %v", err)
		}
		if filled.ID == "" {
			break
		}
		requireSame("once version " + filled.ID + " has its words again")
	}

	takeEveryVersionsWordsOut(t, w.database)
	apitest.SeedExec(t, w.database, "make no words", `create or replace function public.document_version_words(p_text text) returns tsvector
		language sql immutable strict as 'select ''''::tsvector'`)
	if found := documents("without words"); len(found) != 0 {
		t.Errorf("where no words can be made, the search at the cut still finds the documents %v, so it does not rest on them", found)
	}
}

func TestASearchAtACutMakesNoWordsOfATextItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	f := testserver.SeedProjectAccess(t, true)
	takeEveryVersionsWordsOut(t, f.Database)
	apitest.SeedExec(t, f.Database, "refuse to make the words of a text of VAULT", `
		create or replace function public.document_version_words(p_text text) returns tsvector
		language plpgsql immutable strict security definer as $$
		begin
		  if exists (select from public.artifact_versions v join public.artifacts a on a.id = v.artifact_id
		              where a.project_key = 'VAULT' and v.markdown = p_text
		                and not exists (select from public.artifact_versions o join public.artifacts b on b.id = o.artifact_id
		                                 where b.project_key = 'OPEN' and o.markdown = p_text)) then
		    raise exception 'the words of a text of VAULT are made';
		  end if;
		  return public.search_vector('', public.search_document_text(p_text));
		end $$`)
	pastTheTriggers(t, f.Database, `update artifact_versions v set markdown = v.markdown || ' Of the vault.'
		from artifacts a where a.id = v.artifact_id and a.project_key = 'VAULT'`)
	for _, suffix := range []string{"", "&keywords_only=true", "&project=VAULT&keywords_only=true", "&project=OPEN&keywords_only=true"} {
		target := testserver.WithAsOf(t, "/api/v1/search/results?q="+url.QueryEscape(apitest.ProjectAccessWord)+suffix, f.Cut)
		found := f.Search(t, target, "bob")
		if suffix != "&project=VAULT&keywords_only=true" && !slices.Contains(found.Hits, f.Items["OPEN"][1]) {
			t.Errorf("bob reads %v at %s, want OPEN's %s, whose words the search makes", found.Hits, target, f.Items["OPEN"][1])
		}
		for _, item := range f.Items["VAULT"] {
			if slices.Contains(found.Hits, item) {
				t.Errorf("bob reads VAULT's %s at %s", item, target)
			}
		}
	}
	target := testserver.WithAsOf(t, "/api/v1/search/results?keywords_only=true&q="+url.QueryEscape(apitest.ProjectAccessWord), f.Cut)
	if response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, target, nil, "alice"); response.Code == http.StatusOK {
		t.Errorf("alice, who may read VAULT, gets an answer at %s, so the search does not make the words that the test refuses: %s", target, response.Body.String())
	}
}
