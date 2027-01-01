//go:build testhooks

package search_test

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	apiMoveSearch "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/search/searchkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testpg/testdb"
)

func requireBuiltinRanker(t *testing.T, database *store.Store) store.SearchRead {
	t.Helper()
	how, err := database.SearchRead(t.Context(), database.Pool)
	if err != nil {
		t.Fatalf("read how the database ranks: %v", err)
	}
	if !how.Builtin {
		testdb.SkipOutsideCI(t, "the database of DISPATCH_TEST_DATABASE_URL ranks with BM25, and this test needs a server without pg_textsearch")
	}
	return how
}

func builtinReadAnswered(t *testing.T, database *store.Store, parameters searchkit.SearchParametersForTest) searchkit.SearchBM25ReadForTest {
	t.Helper()
	ctx := t.Context()
	apitest.DrainSearchItems(t, ctx, database)
	how := requireBuiltinRanker(t, database)
	(*searchkit.SearchParametersBuiltinForTest(&parameters)), (*searchkit.SearchParametersMissingIndexesForTest(&parameters)) = how.Builtin, how.Missing
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the built-in read's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	read, err := testserver.ReadBM25ForTest(ctx, tx, parameters, searchkit.SearchStatementBound)
	if err != nil {
		t.Fatalf("run the built-in read for %q: %v", (*searchkit.SearchParametersTextForTest(&parameters)), err)
	}
	return read
}

func idsListed(read searchkit.SearchBM25ReadForTest, list string, kinds ...string) []string {
	var ids []string
	for index, id := range searchkit.SearchBM25ReadIdsForTest(&read) {
		if searchkit.SearchBM25ReadListsForTest(&read)[index] == list && slices.Contains(kinds, searchkit.SearchBM25ReadKindsForTest(&read)[index]) {
			ids = append(ids, id)
		}
	}
	return ids
}

func TestTheBuiltinReadOrdersByWordsHeldThenRank(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	const query = "server lease epoch"
	issue := func(title, spec string) string {
		t.Helper()
		return apitest.CreatedIssue(t, "file "+title, apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": "RANK", "title": title, "spec": spec, "force": true}, "alice")).Key
	}
	first := apitest.CreateInteractionIssue(t, handler, "RANK", "Filler", "Nothing here.").Key
	repeated := issue("Outage notes", strings.Repeat("The server. ", 30))
	titled := issue("Server notes", "Nothing here.")
	olderTie := issue("Takeover", "A server without its lease.")
	newerTie := issue("Handover", "A server without its lease.")
	bodied := issue("Failover", "The server holds a lease for one epoch.")
	named := issue("Server lease epoch", "Nothing here.")

	search := func(list string, asked ...string) []string {
		t.Helper()
		kinds, _ := apiMoveSearch.ParseSearchKindsForTest(asked)
		return idsListed(builtinReadAnswered(t, database, *searchkit.NewSearchParametersForTest(searchkit.SearchParametersFieldsForTest{Text: query, Kinds: kinds, Limit: searchkit.SearchDefaultLimitForTest,
			Who: model.Actor{Kind: "user", ID: "alice"}, Viewer: apitest.EveryProjectViewer})), list, asked...)
	}
	if got, want := search(searchkit.SearchListKeywordForTest, "issue"), []string{named, bodied, newerTie, olderTie, titled, repeated}; !slices.Equal(got, want) {
		t.Errorf("the text list orders the issues %v, want %v; %s holds no word", got, want, first)
	}
	if got := search(searchkit.SearchListTitleForTest, "issue"); !slices.Equal(got, []string{named}) {
		t.Errorf("the title list holds the issues %v, want %s alone, whose title holds every word", got, named)
	}

	apitest.SeedExec(t, database, "a time after every document's for the issue", `update issues set created_at = now() + interval '1 day' where key = $1`, named)
	everyWordInName := testserver.CreateProjectDocument(t, handler, "RANK", "Server lease epoch", "The lease.").ID
	twoInBody := testserver.CreateProjectDocument(t, handler, "RANK", "Notes", "A server and its lease.").ID
	documents := func() []string {
		t.Helper()
		return slices.DeleteFunc(search(searchkit.SearchListKeywordForTest, "document"), func(id string) bool { return id != everyWordInName && id != twoInBody })
	}
	if got, want := documents(), []string{everyWordInName, twoInBody}; !slices.Equal(got, want) {
		t.Errorf("the text list orders the documents %v, want %v: a document counts its name", got, want)
	}
	if got, want := search(searchkit.SearchListTitleForTest, "issue", "document"), []string{everyWordInName, named}; !slices.Equal(got, want) {
		t.Errorf("the title list is %v, want %v: the document holds a word in its body too", got, want)
	}

	for _, row := range []struct {
		name       string
		others     int
		countsName bool
	}{
		{"the largest vector under the bound", 80_655, true},
		{"the first vector at the bound", 80_656, false},
		{"a vector that PostgreSQL refuses to join to the name", 87_380, false},
	} {
		apitest.SeedExec(t, database, row.name, `update search_items set search = to_tsvector('english',
			(select 'lease ' || string_agg('w' || lpad(n::text, 6, '0'), ' ') from generate_series(1, $2::int) n))
			where kind = 'document' and id = $1`, everyWordInName, row.others)
		want := []string{twoInBody, everyWordInName}
		if row.countsName {
			want = []string{everyWordInName, twoInBody}
		}
		if got := documents(); !slices.Equal(got, want) {
			t.Errorf("%s: the text list orders the documents %v, want %v", row.name, got, want)
		}
	}

	t.Run("issue placement above its own document works on the built-in path", func(t *testing.T) {
		const word = "zygquxfluxbuiltin"
		embedder := &apitest.FakeEmbedder{Vectors: map[string][]float32{word: apitest.QueryVector()}}
		handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Embedder: embedder})
		requireBuiltinRanker(t, database)
		issueAdded := apitest.CreateInteractionIssue(t, handler, "PLCB", "Pelican roster duties", "Weekly crew notes.")
		testserver.UploadSearchDocument(t, handler, issueAdded.Key, "rollout-plan.md", "# Rollout\n\nThe "+word+" rollout schedule for next quarter.\n")
		issueMoved := apitest.CreateSearchIssue(t, handler, "PLCB", "Kestrel mapping effort", "The "+word+" calibration runs for each cycle.")
		testserver.UploadSearchDocument(t, handler, issueMoved, word+"-mapping.md", "# Mapping\n\nThe "+word+" calibration runs for each cycle.\n")
		issueAbove := apitest.CreateSearchIssue(t, handler, "PLCB", strings.Repeat(word+" ", 3)+"dashboard", "Status overview.")
		testserver.UploadSearchDocument(t, handler, issueAbove, "above-notes.md", "# Notes\n\nThe "+word+" rollout checklist for crews.\n")
		issueAuthor := apitest.CreateSearchIssue(t, handler, "PLCB", "Falcon ledger upkeep", "Routine notes.")
		apitest.UploadAs(t, handler, issueAuthor, "bob-plan.md", "# Ledger\n\nThe "+word+" ledger rollout for the north.\n", "bob")
		testserver.WindowOwedOwners(t, deps)
		apitest.ProcessAllPending(t, database, embedder)

		place := func(results []displaymodel.SearchResult, kind, id string) int {
			return slices.IndexFunc(results, func(r displaymodel.SearchResult) bool { return r.Kind == kind && r.ID == id })
		}
		docOf := func(results []displaymodel.SearchResult, ownerKey string) int {
			return slices.IndexFunc(results, func(r displaymodel.SearchResult) bool { return r.Kind == "document" && r.Owner.Key == ownerKey })
		}

		for _, mode := range []string{"true", "false"} {
			body := apitest.SearchResponse(t, handler, url.Values{"q": {word}, "keywords_only": {mode}}.Encode())
			if mode == "false" && body.Degraded != "" {
				t.Fatalf("setting off, keywords_only=false answered degraded=%q", body.Degraded)
			}
			if added, above := docOf(body.Results, issueAdded.Key), docOf(body.Results, issueAbove); added < 0 || above < 0 {
				t.Fatalf("setting off, keywords_only=%s: the documents of %s and %s stand at %d and %d; want both on the page", mode, issueAdded.Key, issueAbove, added, above)
			}
			if at := place(body.Results, "issue", issueAdded.Key); at >= 0 {
				t.Errorf("setting off, keywords_only=%s added issue %s at %d", mode, issueAdded.Key, at)
			}
			movedAt, specAt := place(body.Results, "issue", issueMoved), docOf(body.Results, issueMoved)
			if movedAt < 0 || movedAt != specAt-1 {
				t.Errorf("setting off, keywords_only=%s: moved issue at %d, spec at %d; want issue directly above spec", mode, movedAt, specAt)
			}
			if aboveAt := place(body.Results, "issue", issueAbove); aboveAt != 0 {
				t.Errorf("setting off, keywords_only=%s: above issue at %d, want 0", mode, aboveAt)
			}
		}

		api.ServerDepsForTest(served).SearchAddedIssues = true
		for _, mode := range []string{"true", "false"} {
			body := apitest.SearchResponse(t, handler, url.Values{"q": {word}, "keywords_only": {mode}}.Encode())
			if mode == "false" && body.Degraded != "" {
				t.Fatalf("setting on, keywords_only=false answered degraded=%q", body.Degraded)
			}
			addedAt, planAt := place(body.Results, "issue", issueAdded.Key), docOf(body.Results, issueAdded.Key)
			if addedAt < 0 || addedAt != planAt-1 {
				t.Errorf("setting on, keywords_only=%s: added issue at %d, plan at %d; want issue directly above plan", mode, addedAt, planAt)
			} else if !strings.Contains(body.Results[addedAt].Snippet, word) || strings.Contains(strings.ToLower(body.Results[addedAt].Snippet), "pelican") {
				t.Errorf("setting on, keywords_only=%s: added issue snippet %q, want plan passage", mode, body.Results[addedAt].Snippet)
			}
		}
		filtered := apitest.SearchResponse(t, handler, url.Values{"q": {word}, "author": {"bob"}}.Encode())
		if docOf(filtered.Results, issueAuthor) < 0 || place(filtered.Results, "issue", issueAuthor) >= 0 {
			t.Errorf("author=bob: doc at %d, issue at %d; want bob's plan and no added alice issue", docOf(filtered.Results, issueAuthor), place(filtered.Results, "issue", issueAuthor))
		}
		phrased := apitest.SearchResponse(t, handler, url.Values{"q": {`"` + word + ` rollout"`}}.Encode())
		if docOf(phrased.Results, issueAdded.Key) < 0 || place(phrased.Results, "issue", issueAdded.Key) >= 0 {
			t.Errorf("phrase query: doc at %d, issue at %d; want document match and no added issue", docOf(phrased.Results, issueAdded.Key), place(phrased.Results, "issue", issueAdded.Key))
		}
	})
}

// TestEqualBuiltinHitsStandByKindThenId: hits of one score and one time stand by kind, then id, as
// the BM25 read places them, whatever their ids. So an issue and its spec, which one request writes
// at one time, stand the spec first and the issue just above it (searchIssueAboveItsDocument),
// whatever the spec's random id.
func TestEqualBuiltinHitsStandByKindThenId(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	requireBuiltinRanker(t, database)
	filler := apitest.CreateInteractionIssue(t, handler, "RANK", "Filler", "Nothing here.")
	const id = "00000000-0000-4000-8000-00000000000"
	for _, row := range []struct{ word, comment, ask string }{
		{"zanzibar", id + "1", id + "2"},
		{"quetzal", id + "4", id + "3"},
	} {
		apitest.SeedExec(t, database, "a comment and an ask of "+row.word+" at one time", `with comment as (
			insert into comments (id, issue_key, author, body, created_at)
			values ($1::uuid, $3, '{"kind":"user","id":"alice"}', $4, '2026-01-01T00:00:00Z'))
			insert into asks (id, issue_key, author, question, created_at)
			values ($2::uuid, $3, '{"kind":"user","id":"alice"}', $4, '2026-01-01T00:00:00Z')`, row.comment, row.ask, filler.Key, row.word)
		apitest.DrainSearchItems(t, t.Context(), database)
		var got []string
		for _, hit := range apitest.SearchResponse(t, handler, url.Values{"q": {row.word}, "keywords_only": {"true"}}.Encode()).Results {
			got = append(got, hit.ID)
		}
		if want := []string{row.ask, row.comment}; !slices.Equal(got, want) {
			t.Errorf("%s: a comment and an ask of one rank and one time stand %v, want the ask first, by kind: %v", row.word, got, want)
		}
	}
	issue, spec := "issue "+filler.Key, "document "+filler.PrimaryArtifactID
	var got []string
	ranks := map[string]float64{}
	for _, hit := range apitest.SearchResponse(t, handler, url.Values{"q": {"the -ferryboat"}, "keywords_only": {"true"}}.Encode()).Results {
		got = append(got, hit.Kind+" "+hit.ID)
		ranks[hit.Kind+" "+hit.ID] = hit.Rank
	}
	if want := []string{issue, spec, "ask " + id + "2", "ask " + id + "3", "comment " + id + "1", "comment " + id + "4"}; !slices.Equal(got, want) {
		t.Errorf("the newest items stand %v, want %v", got, want)
	}
	if above := ranks[issue] - ranks[spec]; math.Abs(above-searchkit.SearchIssueAboveItsDocumentForTest) > 1e-12 {
		t.Errorf("%s ranks %g above its spec %s, want %g: the spec stands first in the read, and the issue just above it",
			filler.Key, above, filler.PrimaryArtifactID, searchkit.SearchIssueAboveItsDocumentForTest)
	}
}

func TestABuiltinReadPastItsBoundAnswersSearchTimeout(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	requireBuiltinRanker(t, database)
	apitest.CreateInteractionIssue(t, handler, "BOUND", "Lighthouse keeper roster", "The keeper logs the tide at dawn.")
	const query = "q=lighthouse&keywords_only=true"
	if answer := apitest.SearchResponse(t, handler, query); len(answer.Results) == 0 || answer.Degraded != "" {
		t.Fatalf("the search before the lock answered %+v", answer)
	}
	testserver.AwaitBackgroundWrites(t, served)
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
	if _, err := holder.Exec(ctx, `lock table search_items in access exclusive mode`); err != nil {
		t.Fatalf("hold search_items: %v", err)
	}
	testserver.EndSearchStatementsAt(t, served, 100*time.Millisecond)
	response := apitest.SearchRequest(t, handler, "q=lighthouse+keeper&keywords_only=true")
	if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusServiceUnavailable || code != apicode.SearchTimeout.V1Name() {
		t.Fatalf("a search held past its bound answered %d %s, want 503 %s", response.Code, response.Body, apicode.SearchTimeout.V1Name())
	}
	testserver.AwaitBackgroundWrites(t, served)
	record := oneSearchRecord(t, database, "words = $1", "lighthouse keeper")
	if !slices.ContainsFunc(record.Steps, func(step searchkit.SearchStepForTest) bool {
		return step.Name == searchkit.SearchStepBM25ReadForTest && step.Outcome == core.SearchOutcomeTimedOutForTest && step.Path == searchkit.SearchBuiltinPathForTest
	}) {
		t.Errorf("the record's steps %+v hold no %s step that timed out on the path %s", record.Steps, searchkit.SearchStepBM25ReadForTest, searchkit.SearchBuiltinPathForTest)
	}
}

func TestAStatusCommentRanksOnItsReadersTextOnTheBuiltinPath(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	requireBuiltinRanker(t, rig.Database)
	parent := rig.Issue(t, apitest.BrokerTestProject, "Parent of a status change", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Child in another project", nil)
	older := testserver.StoreLegacyStatusComment(t, rig, parent, "- "+hidden+" moved from `triage` to `done` (`include_children`)"+strings.Repeat(" moved", 30))
	newer := testserver.StoreLegacyStatusComment(t, rig, parent, "- "+hidden+" moved from `todo` to `done` (`include_children`)")
	rig.MakePrivate(t)
	for _, row := range []struct {
		query string
		want  []string
	}{
		{"moved", []string{newer, older}},
		{"moved -triage", []string{newer, older}},
		{"triage", nil},
	} {
		query := apitest.Keywords(row.query)
		query.Set("kind", "comment")
		response := rig.Send(t, apitest.ScopedToken, http.MethodGet, "/api/v1/search?"+query.Encode(), nil)
		apitest.RequireTaken(t, "search the status comments", response, http.StatusOK)
		answer := apitest.DecodeBody[displaymodel.SearchResponse](t, response)
		var ids []string
		for _, hit := range answer.Results {
			ids = append(ids, hit.ID)
		}
		if !slices.Equal(ids, row.want) || answer.Total != len(row.want) || answer.Degraded != "" {
			t.Errorf("%q answers %v, total %d, degraded %q; want %v on the text the reader may see", row.query, ids, answer.Total, answer.Degraded, row.want)
		}
	}
	whole := rig.AsPerson(t, http.MethodGet, "/api/v1/search?"+url.Values{"q": {"moved"}, "kind": {"comment"}, "keywords_only": {"true"}}.Encode(), nil)
	apitest.RequireTaken(t, "search the status comments as a reader of every project", whole, http.StatusOK)
	if answer := apitest.DecodeBody[displaymodel.SearchResponse](t, whole); len(answer.Results) != 2 || answer.Results[0].ID != older {
		t.Errorf("a reader of every project reads %+v, want %s first, whose stored text holds the word 31 times", answer.Results, older)
	}
}
