//go:build testhooks

package search_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/search"
	"github.com/sjawhar/envoy/internal/dispatch/api/search/searchkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheRelatedChecksKeywordLegMatchesSearchItemsAndNotTheItemsOwnColumn: the check's keyword
// leg matches an item by its row of search_items, the index the search items worker keeps after
// each write commits (relatedKeywordMatches), and never by the item's own search column, which a
// trigger keeps inside the write. Two issues of one project are written and taken by the worker,
// and then each one's row of search_items is rewritten under it, with no queue row left to take
// it back: the first's row holds the text's one rare word, which its own column does not; the
// second's own column holds the word, which its row no longer does. The check of that word offers
// the first alone. A leg that reads the items' own columns offers the second alone.
func TestTheRelatedChecksKeywordLegMatchesSearchItemsAndNotTheItemsOwnColumn(t *testing.T) {
	t.Parallel()
	const word = "Zorblaxian"
	handler, database, deps := testserver.NewTestServer(t, testserver.TestServerOptions{Clock: clocktest.Held()})
	apitest.CreateSuggestionProject(t, handler, "SITEMS")
	keys := apitest.SeedRelatedTitles(t, database, "SITEMS", []string{
		"Harbour lantern rota", word + " harbour lantern rota", "Quarry ledger audit", "Orchard crate weights",
	})
	indexed, stale := keys[0], keys[1]
	apitest.DrainSearchItems(t, t.Context(), database)
	apitest.SeedExec(t, database, "the first issue's row of search_items, holding the word its own column does not", `
		update search_items set text = $2, search = to_tsvector('english', $2)
		 where kind = 'issue' and id = $1`, indexed, word+" harbour lantern rota")
	apitest.SeedExec(t, database, "the second issue's row of search_items, without the word its own column holds", `
		update search_items set text = $2, search = to_tsvector('english', $2)
		 where kind = 'issue' and id = $1`, stale, "Harbour lantern rota")

	suggestions := awaitRelatedCheck(t, testserver.DirectServer(deps),
		*searchkit.NewRelatedInputForTest(searchkit.RelatedInputFieldsForTest{Project: "SITEMS", Text: word, Viewer: search.FixedRelatedViewerForTest(apitest.EveryProjectViewer)}))
	if got := apitest.RelatedOwnerKeys(suggestions.Related); !slices.Equal(got, []string{indexed}) {
		t.Fatalf("the check of %q offers %v (%+v), want %s alone: its row of search_items holds the word, and %s's own column alone holds it",
			word, got, suggestions, indexed, stale)
	}
}

// TestTheRelatedChecksKeywordMatchReadsAStatusCommentAsItsReaderReadsIt: the check's keyword match
// matches a status comment by the words of its reader's projection of it, not by its stored words,
// as search does (relatedKeywordCoordination, searchBM25ReadSQL). The comment, on a BRK issue,
// names a PRIV issue on a line that alone holds one rare word, and a BRK issue on a line that alone
// holds another. For a reader of BRK who may not read PRIV, the match offers the comment for the
// BRK line's word and not for the PRIV line's. The control is the same match with the exclusion
// of the stored words removed: it offers the comment for the PRIV line's word, so the exclusion is
// what keeps that word from matching.
func TestTheRelatedChecksKeywordMatchReadsAStatusCommentAsItsReaderReadsIt(t *testing.T) {
	t.Parallel()
	const privateWord, visibleWord = "quillfrond", "zarvex"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of a status change", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Child in another project", nil)
	visible := rig.Issue(t, apitest.BrokerTestProject, "Child in the same project", nil)
	comment := testserver.StoreLegacyStatusComment(t, rig, parent, "Dispatch changed the issues below.\n\n"+
		"- "+hidden+" moved from `"+privateWord+"` to `done` (`include_children`)\n"+
		"- "+visible+" moved from `"+visibleWord+"` to `done` (`include_children`)")
	rig.MakePrivate(t)
	apitest.DrainSearchItems(t, t.Context(), rig.Database)
	viewer := model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.BrokerTestProject}}
	terms := func(word string) searchkit.RelatedTerms {
		return searchkit.RelatedTerms{TSQuery: "'" + word + "'", Terms: []searchkit.RelatedTermForTest{{Lexeme: word, IDF: 1}}}
	}
	offered := func(matches searchkit.RelatedMatches) bool {
		ids := *searchkit.RelatedMatchesIdsForTest(&matches)
		kinds := *searchkit.RelatedMatchesKindsForTest(&matches)
		for index, id := range ids {
			if kinds[index] == "comment" && id == comment {
				return true
			}
		}
		return false
	}
	match := func(word string) searchkit.RelatedMatches {
		t.Helper()
		matches, err := searchkit.RelatedMatchKeywordsForTest(t.Context(), rig.Database.Pool, apitest.BrokerTestProject, viewer, terms(word), nil)
		if err != nil {
			t.Fatalf("match %q: %v", word, err)
		}
		return matches
	}
	if !offered(match(visibleWord)) {
		t.Errorf("the match of %q does not offer the status comment %s, whose projection holds it", visibleWord, comment)
	}
	if offered(match(privateWord)) {
		t.Errorf("the match of %q offers the status comment %s by a word of the line that names %s, which the reader may not read", privateWord, comment, hidden)
	}

	unexcluded := strings.Replace(searchkit.RelatedKeywordMatchesQueryForTest, searchkit.RelatedRawStatusCommentExclusionForTest, "", 1)
	if unexcluded == searchkit.RelatedKeywordMatchesQueryForTest {
		t.Fatal("the match holds no exclusion of a status comment's stored words to remove")
	}
	rows, err := rig.Database.Pool.Query(t.Context(), unexcluded, searchkit.RelatedMatchArgumentsForTest(apitest.BrokerTestProject, viewer, terms(privateWord), nil)...)
	if err != nil {
		t.Fatalf("match %q with the exclusion removed: %v", privateWord, err)
	}
	defer rows.Close()
	var control searchkit.RelatedMatches
	controlKinds := searchkit.RelatedMatchesKindsForTest(&control)
	controlIDs := searchkit.RelatedMatchesIdsForTest(&control)
	for rows.Next() {
		var (
			kind, id string
			written  time.Time
			rank     float64
		)
		if err := rows.Scan(&kind, &id, &written, &rank); err != nil {
			t.Fatal(err)
		}
		*controlKinds, *controlIDs = append(*controlKinds, kind), append(*controlIDs, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !offered(control) {
		t.Errorf("with the exclusion removed the match of %q does not offer the status comment %s: the fixture does not reach the exclusion", privateWord, comment)
	}
}

// TestTheRelatedChecksKeywordMatchGoesPastWhatItsReaderMayNotOpen: a match that the reader may not
// open takes no place from one below it, however many there are. Three comments hold one of the two
// words. Above them, by both words, stand more comments than the check takes of a kind
// (contracts.SearchKindDepth) twice: those of an issue of PRIV whose rows of the index still name BRK,
// and deleted ones whose rows still stand. The match gives the reader of BRK the three, as it does
// when the index no longer has the others. A match that cuts each kind before it tests the rows gives
// none of them.
func TestTheRelatedChecksKeywordMatchGoesPastWhatItsReaderMayNotOpen(t *testing.T) {
	t.Parallel()
	const many = contracts.SearchKindDepth + 20
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	comment := func(issue, body string, count int) {
		t.Helper()
		apitest.SeedExec(t, rig.Database, "comments of "+issue, `
			insert into comments (issue_key, author, body)
			select $1, '{"kind":"user","id":"alice"}', $2 || n from generate_series(1, $3::int) n`, issue, body, count)
	}
	open := rig.Issue(t, apitest.BrokerTestProject, "Harbour lantern rota", nil)
	comment(open, "The zorblax was counted ", 3)
	deleted := rig.Issue(t, apitest.BrokerTestProject, "Lantern wicks", nil)
	comment(deleted, "The zorblax needs a quillfrond ", many)
	private := rig.Issue(t, apitest.PrivateTestProject, "Lantern glass", nil)
	comment(private, "The zorblax needs a quillfrond ", many)
	rig.MakePrivate(t)
	apitest.DrainSearchItems(t, t.Context(), rig.Database)
	apitest.SeedExec(t, rig.Database, "the deleted comments", `update comments set deleted_at = now(), deleted_by = author, body = '' where issue_key = $1`, deleted)
	apitest.SeedExec(t, rig.Database, "the rows of the private issue, which still name the open project", `
		update search_items set project_key = $2 where kind = 'comment' and issue_key = $1`, private, apitest.BrokerTestProject)
	hidden := []string{deleted, private}
	if rows := apitest.CountRows(t, rig.Database, `select count(*) from search_items where kind = 'comment' and project_key = $1 and issue_key = any($2)`, apitest.BrokerTestProject, hidden); rows != 2*many {
		t.Fatalf("the index holds %d rows that the reader may not open, want %d", rows, 2*many)
	}
	var want []string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select array_agg(id::text order by id::text) from comments where issue_key = $1`, open).Scan(&want); err != nil {
		t.Fatal(err)
	}

	viewer := model.Viewer{Open: true, AnyPrivate: true, Sees: []string{apitest.BrokerTestProject}}
	picked := searchkit.RelatedTerms{TSQuery: "'zorblax' | 'quillfrond'", Terms: []searchkit.RelatedTermForTest{{Lexeme: "zorblax", IDF: 1}, {Lexeme: "quillfrond", IDF: 2}}}
	found := func() []string {
		t.Helper()
		matches, err := searchkit.RelatedMatchKeywordsForTest(t.Context(), rig.Database.Pool, apitest.BrokerTestProject, viewer, picked, nil)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Sorted(slices.Values(*searchkit.RelatedMatchesIdsForTest(&matches)))
	}
	if got := found(); !slices.Equal(got, want) {
		t.Errorf("below %d matches that the reader may not open the match gives %v, want %v", 2*many, got, want)
	}
	apitest.SeedExec(t, rig.Database, "the index without them", `delete from search_items where kind = 'comment' and issue_key = any($1)`, hidden)
	if got := found(); !slices.Equal(got, want) {
		t.Errorf("with the index rid of them the match gives %v, want %v", got, want)
	}
}

// TestTheRelatedCheckOffersAStatusCommentInItsReadersText: the snippet of an offered status comment
// is cut from its reader's projection of it, as search's is (searchPresentTexts), where the check
// has a route of its own and where a create runs it. The comment names an issue of PRIV on the line
// below the one that holds the check's word. A token of BRK alone is offered the comment with
// neither that issue's key nor the status that its line gives. The control is the owner of PRIV,
// whose snippet of the same comment holds both.
func TestTheRelatedCheckOffersAStatusCommentInItsReadersText(t *testing.T) {
	t.Parallel()
	const privateWord, visibleWord = "quillfrond", "zarvex"
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of a status change", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Child in another project", nil)
	visible := rig.Issue(t, apitest.BrokerTestProject, "Child in the same project", nil)
	comment := testserver.StoreLegacyStatusComment(t, rig, parent, "Dispatch changed the issues below.\n\n"+
		"- "+visible+" moved from `"+visibleWord+"` to `done`\n"+
		"- "+hidden+" moved from `"+privateWord+"` to `done`")
	rig.MakePrivate(t)
	apitest.DrainSearchItems(t, t.Context(), rig.Database)
	withoutHighlight := strings.NewReplacer("<mark>", "", "</mark>", "")
	for _, reader := range []struct {
		name string
		send func(path string, body any) *httptest.ResponseRecorder
		sees bool
	}{
		{"the owner of PRIV", func(path string, body any) *httptest.ResponseRecorder {
			return rig.AsPerson(t, http.MethodPost, path, body)
		}, true},
		{"a token of BRK alone", func(path string, body any) *httptest.ResponseRecorder {
			return rig.Send(t, apitest.ScopedToken, http.MethodPost, path, body)
		}, false},
	} {
		checked := apitest.DecodeBody[displaymodel.Suggestions](t, apitest.WantStatus(t, reader.name+" checks a text", reader.send(
			"/api/v1/projects/"+apitest.BrokerTestProject+"/related", map[string]any{"text": visibleWord, "keywords_only": true}), http.StatusOK))
		created := testserver.CreatedSuggestions(t, apitest.WantStatus(t, reader.name+" files an issue", reader.send(
			"/api/v1/issues", map[string]any{"project": apitest.BrokerTestProject, "title": "Notes on " + visibleWord, "force": true}), http.StatusCreated))
		for way, suggestions := range map[string]displaymodel.Suggestions{"the check's route": checked, "a create": created} {
			at := slices.IndexFunc(suggestions.Related, func(offer displaymodel.WriteSuggestion) bool { return offer.ID == comment })
			if at < 0 {
				t.Errorf("%s, %s: the check of %q offers %+v, not the status comment %s", reader.name, way, visibleWord, suggestions.Related, comment)
				continue
			}
			snippet := withoutHighlight.Replace(suggestions.Related[at].Snippet)
			if !strings.Contains(snippet, visibleWord) {
				t.Errorf("%s, %s: the snippet %q lacks the word that matched", reader.name, way, snippet)
			}
			for _, private := range []string{hidden, privateWord} {
				if strings.Contains(snippet, private) != reader.sees {
					t.Errorf("%s, %s: the snippet %q holds %q: %t, want %t", reader.name, way, snippet, private, !reader.sees, reader.sees)
				}
			}
		}
	}
}

// TestARelatedCheckOffersNothingDeletedAfterItsMatch: a comment or a document that is deleted
// between the check's match and its meaning stage is in no offer. The same check before the
// delete offers it, the control. The clock is held, so the meaning stage's answer is the check's.
func TestARelatedCheckOffersNothingDeletedAfterItsMatch(t *testing.T) {
	t.Parallel()
	const text = "The quillowbrook ledger drifted."
	for _, kind := range []struct {
		name   string
		write  func(t *testing.T, handler http.Handler, issue string) string
		remove string
	}{
		{"comment", func(t *testing.T, handler http.Handler, issue string) string {
			return apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": text}, "alice").ID
		}, `update comments set body = '', deleted_at = now(), deleted_by = '{"kind":"user","id":"alice"}' where id = $1::uuid`},
		{"document", func(t *testing.T, handler http.Handler, issue string) string {
			return testserver.UploadIssueDocument(t, handler, issue, "drift.md", text+"\n").ID
		}, `insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
			values ($1::uuid, now(), '{"kind":"user","id":"alice"}', 1)`},
	} {
		t.Run(kind.name, func(t *testing.T) {
			t.Parallel()
			hook := &apitest.BetweenTheStagesReads{Acted: make(chan struct{})}
			handler, database, _, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{
				Tracer: hook, Embedder: &apitest.FakeEmbedder{}, Clock: clocktest.Held(),
			})
			issue := apitest.CreateInteractionIssue(t, handler, "HOME", "Home notes", "Notes on the home.")
			id := kind.write(t, handler, issue.Key)
			offered := func(what string) bool {
				t.Helper()
				made := apitest.DecodeBody[displaymodel.Suggestions](t, apitest.WantStatus(t, what, apitest.DispatchRequest(t, handler, http.MethodPost,
					"/api/v1/projects/HOME/related", map[string]any{"title": "Quillowbrook ledger"}, "alice"), http.StatusOK))
				if made.Search != searchkit.RelatedMeaningAndKeywords {
					t.Fatalf("%s searched by %q, want %q: the meaning stage reads after the match", what, made.Search, searchkit.RelatedMeaningAndKeywords)
				}
				return slices.ContainsFunc(made.Related, func(offer displaymodel.WriteSuggestion) bool { return offer.ID == id })
			}
			if !offered("control: the check before the delete") {
				t.Fatalf("control: the check does not offer the %s %s", kind.name, id)
			}
			var removeErr error
			hook.Act = func() { _, removeErr = database.Pool.Exec(context.Background(), kind.remove, id) }
			testserver.AwaitQuietDatabase(t, database, false)
			hook.Armed.Store(true)
			still := offered("the check during which the " + kind.name + " is deleted")
			select {
			case <-hook.Acted:
			default:
				t.Fatalf("the check sent no match, so the %s was not deleted after it", kind.name)
			}
			if removeErr != nil {
				t.Fatalf("delete the %s: %v", kind.name, removeErr)
			}
			if still {
				t.Errorf("the check offers the %s %s, deleted after its match", kind.name, id)
			}
		})
	}
}

// TestARelatedCheckOffersNoStatusCommentByALineHiddenAfterItsMatch: the check of a word that only
// the PRIV line of a status comment holds matches the comment, and the reader loses PRIV before the
// meaning stage, which then offers the comment by no word that the reader may not read. The same
// check before that offers it, the control.
func TestARelatedCheckOffersNoStatusCommentByALineHiddenAfterItsMatch(t *testing.T) {
	t.Parallel()
	const privateWord = "quillfrond"
	hook := &apitest.BetweenTheStagesReads{Acted: make(chan struct{})}
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{Tracer: hook, Embedder: &apitest.FakeEmbedder{}, Clock: clocktest.Held()})
	apitest.SeedSnapshotReader(t, rig.Database)
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of a status change", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Child in another project", nil)
	comment := testserver.StoreLegacyStatusComment(t, rig, parent, "Dispatch changed the issues below.\n\n"+
		"- "+hidden+" moved from `"+privateWord+"` to `done` (`include_children`)")
	offered := func(what string) bool {
		t.Helper()
		response := rig.Serve(apitest.WithPerson(apitest.BrokerRequest(t, http.MethodPost, "/api/v2/projects/"+apitest.BrokerTestProject+"/related-searches",
			map[string]any{"title": privateWord}, "", ""), apitest.SnapshotReader))
		made := apitest.DecodeBody[displaymodel.Suggestions](t, apitest.WantStatus(t, what, response, http.StatusOK))
		if made.Search != searchkit.RelatedMeaningAndKeywords {
			t.Fatalf("%s searched by %q, want %q: the meaning stage reads after the match", what, made.Search, searchkit.RelatedMeaningAndKeywords)
		}
		return slices.ContainsFunc(made.Related, func(offer displaymodel.WriteSuggestion) bool { return offer.ID == comment })
	}
	if !offered("control: the check while " + apitest.SnapshotReader + " reads " + apitest.PrivateTestProject) {
		t.Fatalf("control: the check of %q does not offer the status comment %s", privateWord, comment)
	}
	var takeErr error
	hook.Act = func() { takeErr = apitest.TakeProject(rig.Database, rig.Deps.Events, apitest.PrivateTestProject) }
	testserver.AwaitQuietDatabase(t, rig.Database, false)
	hook.Armed.Store(true)
	still := offered("the check during which " + apitest.SnapshotReader + " loses " + apitest.PrivateTestProject)
	hook.RequireActed(t, "the check of "+privateWord, &takeErr)
	if still {
		t.Errorf("the check offers the status comment %s by %q, a word of the line that names %s, which the reader may no longer read", comment, privateWord, hidden)
	}
}
