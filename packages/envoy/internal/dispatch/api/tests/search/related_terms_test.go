//go:build testhooks

package search_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

func relatedTermsServer(t *testing.T) (http.Handler, *store.Store, *api.ServerForTest) {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	return handler, database, served
}

func pickTerms(t *testing.T, srv *api.ServerForTest, project, text string, exclude core.RelatedExclusionForTest) core.RelatedTermsForTest {
	t.Helper()
	picked, err := api.ServerPickRelatedTermsForTest(srv, context.Background(), api.ServerDepsForTest(srv).Store.Pool, project, text, text, exclude, core.ProbeUnknownTermsForTest)
	if err != nil {
		t.Fatalf("pick related terms: %v", err)
	}
	return picked
}

func termLexemes(picked core.RelatedTermsForTest) []string {
	lexemes := make([]string, len(picked.Terms))
	for index, term := range picked.Terms {
		lexemes[index] = term.Lexeme
	}
	return lexemes
}

func pickedTerm(picked core.RelatedTermsForTest, lexeme string) (core.RelatedTermForTest, bool) {
	for _, term := range picked.Terms {
		if term.Lexeme == lexeme {
			return term, true
		}
	}
	return core.RelatedTermForTest{}, false
}

func addIssueComment(t *testing.T, handler http.Handler, issueKey, body string) {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey+"/comments", map[string]any{"body": body}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("comment on %s: status=%d body=%s", issueKey, response.Code, response.Body.String())
	}
}

func TestRelatedTermsCapAt25(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "CAP")
	var rare []string
	for index := range 30 {
		word := fmt.Sprintf("zorb%c%cvex", 'a'+index/26, 'a'+index%26)
		rare = append(rare, word)
		apitest.CreateSearchIssue(t, handler, "CAP", "Calibrate the "+word, "")
	}
	testserver.RefreshTermStats(t, database, "CAP")

	words := append([]string{}, rare...)
	filler := []string{"lorem", "ipsum", "dolor", "amet", "consectetur", "adipiscing", "elit", "tempor", "incididunt", "labore"}
	for index := 0; len(words) < 10000; index++ {
		words = append(words, filler[index%len(filler)])
	}
	picked := pickTerms(t, srv, "CAP", strings.Join(words, " "), core.RelatedExclusionForTest{})
	if len(picked.Terms) != core.RelatedTermLimitForTest {
		t.Fatalf("picked %d terms %v, want %d of the 30 rare words", len(picked.Terms), termLexemes(picked), core.RelatedTermLimitForTest)
	}
}

func TestRelatedTermsDropAWordInMoreThanATenthOfTheProject(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "COMMON")
	for index := range 110 {
		apitest.CreateSearchIssue(t, handler, "COMMON", fmt.Sprintf("Widget fixture %d", index), "")
	}
	for _, word := range []string{"zephyr", "quokka", "marimba", "obsidian"} {
		apitest.CreateSearchIssue(t, handler, "COMMON", "The "+word+" ledger", "")
	}
	items := testserver.RefreshTermStats(t, database, "COMMON")
	if items/10 <= core.RelatedCommonFloorForTest {
		t.Fatalf("the project has %d items, too few for a tenth of it to pass %d", items, core.RelatedCommonFloorForTest)
	}

	picked := pickTerms(t, srv, "COMMON", "widget zephyr quokka marimba obsidian", core.RelatedExclusionForTest{})
	if _, ok := pickedTerm(picked, "widget"); ok {
		t.Fatalf("picked %v, want no 'widget': it is in 110 of %d items", termLexemes(picked), items)
	}
	want := []string{"marimba", "obsidian", "quokka", "zephyr"}
	if got := termLexemes(picked); !slices.Equal(got, want) {
		t.Fatalf("picked %v, want the four rare words %v, ordered by lexeme at equal score", got, want)
	}
	if !picked.StatsPresent || picked.Items != items {
		t.Fatalf("stats present=%v items=%d, want true and %d", picked.StatsPresent, picked.Items, items)
	}
}

func TestRelatedTermsDropNumbersAndHexRuns(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "NOISE")
	title := "Rollout 20261027 broke at deadbeefcafe1234 on 1.2.3"
	apitest.CreateSearchIssue(t, handler, "NOISE", title, "")
	testserver.RefreshTermStats(t, database, "NOISE")

	picked := pickTerms(t, srv, "NOISE", title, core.RelatedExclusionForTest{})
	for _, noise := range []string{"20261027", "deadbeefcafe1234", "1.2.3"} {
		if _, ok := pickedTerm(picked, noise); ok {
			t.Fatalf("picked %v, want no %q", termLexemes(picked), noise)
		}
	}
	if _, ok := pickedTerm(picked, "rollout"); !ok {
		t.Fatalf("picked %v, want 'rollout' beside the dropped numbers", termLexemes(picked))
	}
}

func TestRelatedTermsLeaveOutAWordOnlyTheExcludedSourceHolds(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "OWN")
	source := apitest.CreateSearchIssue(t, handler, "OWN", "Quixotic rollout plan", "The quixotic part.")
	addIssueComment(t, handler, source, "Still quixotic.")
	apitest.CreateSearchIssue(t, handler, "OWN", "Gizmo inventory", "")
	testserver.RefreshTermStats(t, database, "OWN")

	unexcluded := pickTerms(t, srv, "OWN", "quixotic gizmo", core.RelatedExclusionForTest{})
	if term, ok := pickedTerm(unexcluded, "quixot"); !ok || term.DF != 3 {
		t.Fatalf("with nothing excluded picked %+v, want 'quixot' at df 3 (issue, spec, comment)", unexcluded.Terms)
	}
	excluded := pickTerms(t, srv, "OWN", "quixotic gizmo", *core.NewRelatedExclusionForTest(core.RelatedExclusionFieldsForTest{IssueKey: source}))
	if got := termLexemes(excluded); !slices.Equal(got, []string{"gizmo"}) {
		t.Fatalf("excluding %s picked %v, want only 'gizmo'", source, got)
	}
}

func TestRelatedTermsProbeLexemesWrittenSinceTheRefresh(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "PROBE")
	apitest.CreateSearchIssue(t, handler, "PROBE", "Harbour crane schedule", "")
	testserver.AwaitTermStatsRefresh(t, srv, "PROBE")
	testserver.RefreshTermStats(t, database, "PROBE")
	apitest.CreateSearchIssue(t, handler, "PROBE", "Flamingo enclosure", "")
	document := testserver.CreateProjectDocument(t, handler, "PROBE", "Island notes", "# Notes\nZanzibar ferries.\n")

	picked := pickTerms(t, srv, "PROBE", "flamingo pelican zanzibar crane", core.RelatedExclusionForTest{})
	for _, lexeme := range []string{"flamingo", "zanzibar"} {
		if term, ok := pickedTerm(picked, lexeme); !ok || term.DF != 1 {
			t.Fatalf("picked %+v, want %q probed at df 1", picked.Terms, lexeme)
		}
	}
	if _, ok := pickedTerm(picked, "pelican"); ok {
		t.Fatalf("picked %v, want no 'pelican': no item holds it", termLexemes(picked))
	}
	if !picked.StatsPresent {
		t.Fatal("stats present = false, want true: the project was refreshed")
	}

	excluded := pickTerms(t, srv, "PROBE", "flamingo pelican zanzibar crane", *core.NewRelatedExclusionForTest(core.RelatedExclusionFieldsForTest{ArtifactID: document.ID}))
	if _, ok := pickedTerm(excluded, "zanzibar"); ok {
		t.Fatalf("excluding the document picked %v, want no 'zanzibar': only it holds the word", termLexemes(excluded))
	}
}

func TestRelatedTermsProbeAProjectWithNoStatisticsAndStartItsRefresh(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "FRESH")
	apitest.CreateSearchIssue(t, handler, "FRESH", "Lighthouse lens", "")
	testserver.AwaitTermStatsRefresh(t, srv, "FRESH")
	if _, err := database.Pool.Exec(context.Background(), `
		delete from search_term_stats where project_key = 'FRESH';
		delete from search_term_totals where project_key = 'FRESH'`); err != nil {
		t.Fatalf("drop the statistics the seeding check's refresh wrote: %v", err)
	}

	picked := pickTerms(t, srv, "FRESH", "lighthouse beacon", core.RelatedExclusionForTest{})
	if picked.StatsPresent || picked.Items != 0 {
		t.Fatalf("stats present=%v items=%d, want probe mode", picked.StatsPresent, picked.Items)
	}
	if term, ok := pickedTerm(picked, "lighthous"); !ok || term.DF != 1 || len(picked.Terms) != 1 {
		t.Fatalf("picked %+v, want only 'lighthous' probed at df 1", picked.Terms)
	}
	testserver.AwaitTermStatsRefresh(t, srv, "FRESH")
	var items int
	if err := database.Pool.QueryRow(context.Background(), `select items from search_term_totals where project_key = 'FRESH'`).Scan(&items); err != nil {
		t.Fatalf("read the refreshed totals: %v", err)
	}
	if items == 0 {
		t.Fatal("the refreshed totals count no items")
	}
}

// If this test fails because it is brittle, delete it.
func TestRelatedTermsHoldToTheMatchBudget(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "BUDGET")
	if _, err := database.Pool.Exec(context.Background(), `
		insert into search_term_totals (project_key, items, refreshed_at) values ('BUDGET', 100000, now());
		insert into search_term_stats (project_key, lexeme, ndoc) values
		  ('BUDGET', 'alpha', 2000), ('BUDGET', 'bravo', 1500), ('BUDGET', 'charli', 100)`); err != nil {
		t.Fatalf("seed statistics: %v", err)
	}

	picked := pickTerms(t, srv, "BUDGET", "alpha bravo charlie", core.RelatedExclusionForTest{})
	if got := termLexemes(picked); !slices.Equal(got, []string{"charli", "bravo"}) {
		t.Fatalf("picked %v, want charli and bravo (df 1,600) and not alpha, which would make 3,600", got)
	}
	if picked.Terms[0].Surface != "charlie" {
		t.Fatalf("charli's surface = %q, want the text's own 'charlie'", picked.Terms[0].Surface)
	}
}

func seedTermStats(t *testing.T, database *store.Store, project string, items int, df map[string]int) {
	t.Helper()
	ctx := context.Background()
	if _, err := database.Pool.Exec(ctx,
		`insert into search_term_totals (project_key, items, refreshed_at) values ($1, $2, now())`, project, items); err != nil {
		t.Fatalf("seed %s's totals: %v", project, err)
	}
	for lexeme, ndoc := range df {
		if _, err := database.Pool.Exec(ctx,
			`insert into search_term_stats (project_key, lexeme, ndoc) values ($1, $2, $3)`, project, lexeme, ndoc); err != nil {
			t.Fatalf("seed %s's df of %q: %v", project, lexeme, err)
		}
	}
}

func summedDF(picked core.RelatedTermsForTest) int {
	sum := 0
	for _, term := range picked.Terms {
		sum += term.DF
	}
	return sum
}

func TestRelatedTermsSkipAWordPastTheMatchBudgetAndKeepTheRarerOnes(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "SKIP")
	seedTermStats(t, database, "SKIP", 20000, map[string]int{"deploy": 1800, "rollout": 1500, "quokka": 1, "xanthan": 2})

	text := "Quokka xanthan" + strings.Repeat(" deploy", 30) + strings.Repeat(" rollout", 20)
	picked := pickTerms(t, srv, "SKIP", text, core.RelatedExclusionForTest{})
	if got, want := termLexemes(picked), []string{"deploy", "quokka", "xanthan"}; !slices.Equal(got, want) {
		t.Fatalf("picked %v, want %v: rollout (df 1,500) after deploy (1,800) passes 3,000 and is skipped", got, want)
	}
	if sum := summedDF(picked); sum > core.RelatedMatchBudgetForTest {
		t.Fatalf("chosen terms' summed df = %d, past the budget %d", sum, core.RelatedMatchBudgetForTest)
	}
}

func TestRelatedTermsSkipASingleWordPastTheMatchBudget(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "LONE")
	seedTermStats(t, database, "LONE", 100000, map[string]int{"alpha": 5000, "quokka": 1, "xanthan": 2})

	text := "Quokka xanthan" + strings.Repeat(" alpha", 50)
	picked := pickTerms(t, srv, "LONE", text, core.RelatedExclusionForTest{})
	if got, want := termLexemes(picked), []string{"quokka", "xanthan"}; !slices.Equal(got, want) {
		t.Fatalf("picked %v, want %v: alpha (df 5,000) passes the budget alone and is skipped", got, want)
	}
}

func TestRelatedTermsRefreshCountsADocumentOnceAtItsLatestVersion(t *testing.T) {
	t.Parallel()
	handler, database, _ := relatedTermsServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "VERS", "Instruments", "The astrolabe measures altitude.\n")
	edit := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops":   []map[string]string{{"op": "replace", "find": "astrolabe", "with": "sextant"}},
		"actor": apitest.SessionActor(),
	})
	if edit.Code != http.StatusOK {
		t.Fatalf("edit document: status=%d body=%s", edit.Code, edit.Body.String())
	}
	testwait.Until(t, "the edit's second artifact version (versions counted)", func() (int, bool) {
		var versions int
		if err := database.Pool.QueryRow(context.Background(), "select count(*) from artifact_versions where artifact_id = $1", issue.PrimaryArtifactID).Scan(&versions); err != nil {
			t.Fatalf("count artifact versions: %v", err)
		}
		return versions, versions >= 2
	})

	if items := testserver.RefreshTermStats(t, database, "VERS"); items != 2 {
		t.Fatalf("items = %d, want 2: the issue and its spec, once", items)
	}
	rows, err := database.Pool.Query(context.Background(), `select lexeme, ndoc from search_term_stats where project_key = 'VERS'`)
	if err != nil {
		t.Fatalf("read statistics: %v", err)
	}
	ndoc := map[string]int{}
	for rows.Next() {
		var lexeme string
		var count int
		if err := rows.Scan(&lexeme, &count); err != nil {
			t.Fatalf("scan statistics: %v", err)
		}
		ndoc[lexeme] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read statistics: %v", err)
	}
	if _, counted := ndoc["astrolab"]; counted {
		t.Fatalf("statistics %v count 'astrolab', which only the older version holds", ndoc)
	}
	if ndoc["sextant"] != 2 || ndoc["altitud"] != 2 || ndoc["instrument"] != 1 {
		t.Fatalf("statistics %v, want 'sextant' and 'altitud' in the issue and the one latest version, and 'instrument' in the issue alone", ndoc)
	}
}

func TestRelatedTermsQueryCastsAndMatchesTheItemsHoldingTheChosenWords(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "CAST")
	walrus := apitest.CreateSearchIssue(t, handler, "CAST", "Walrus migration", "")
	tundra := apitest.CreateSearchIssue(t, handler, "CAST", "Tundra survey", "")
	other := apitest.CreateSearchIssue(t, handler, "CAST", "Glacier survey", "")
	testserver.RefreshTermStats(t, database, "CAST")

	picked := pickTerms(t, srv, "CAST", "Walruses crossing the tundra, 2026", core.RelatedExclusionForTest{})
	if term, _ := pickedTerm(picked, "walrus"); term.Surface != "Walruses" {
		t.Fatalf("walrus's surface = %q, want the text's own 'Walruses'", term.Surface)
	}
	const seen = 9
	rows, err := database.Pool.Query(context.Background(), core.RelatedQOpenerForTest(seen)+core.SearchQueryBodyForTest(testserver.SearchKeywordLegsSQL, core.SearchFusedSQLForTest, "", seen),
		picked.TSQuery, "CAST", api.SearchMaxLimitForTest, "", core.HeadlineOptionsForTest, 0, contracts.SearchKindDepth, core.SearchFusionKForTest,
		refs.VisibilityArg(model.Actor{}), access.VisibilityArgument(apitest.EveryProjectViewer), false, nil)
	if err != nil {
		t.Fatalf("run the keyword body under the related q: %v", err)
	}
	response, err := core.ScanSearchRowsForTest(rows, "", api.SearchMaxLimitForTest, 0, false)
	rows.Close()
	if err != nil {
		t.Fatalf("scan the keyword results: %v", err)
	}
	found := map[string]bool{}
	for _, result := range response.Results {
		if result.Kind == "issue" {
			found[result.ID] = true
		}
	}
	if !found[walrus] || !found[tundra] || found[other] {
		t.Fatalf("issues found %v, want %s and %s and not %s", found, walrus, tundra, other)
	}
}

func TestRelatedTermsSurfacesComeFromTheTitleAlone(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "SURF")
	apitest.CreateSearchIssue(t, handler, "SURF", "Walrus migration", "")
	apitest.CreateSearchIssue(t, handler, "SURF", "Tundra survey", "")
	apitest.CreateSearchIssue(t, handler, "SURF", "Glacier survey", "")
	testserver.RefreshTermStats(t, database, "SURF")

	title := "Walruses on the move"
	text := title + "\nThey cross the tundra each spring."
	picked, err := api.ServerPickRelatedTermsForTest(srv, context.Background(), api.ServerDepsForTest(srv).Store.Pool, "SURF", text, title, core.RelatedExclusionForTest{}, core.ProbeUnknownTermsForTest)
	if err != nil {
		t.Fatalf("pick related terms: %v", err)
	}
	walrus, pickedWalrus := pickedTerm(picked, "walrus")
	tundra, pickedTundra := pickedTerm(picked, "tundra")
	if !pickedWalrus || !pickedTundra || walrus.Surface != "Walruses" || tundra.Surface != "" {
		t.Fatalf("terms %+v, want walrus written 'Walruses' as the title has it and tundra, only in the spec, with no surface", picked.Terms)
	}
	untitled, err := api.ServerPickRelatedTermsForTest(srv, context.Background(), api.ServerDepsForTest(srv).Store.Pool, "SURF", text, "", core.RelatedExclusionForTest{}, core.ProbeUnknownTermsForTest)
	if err != nil {
		t.Fatalf("pick related terms with no title: %v", err)
	}
	if got, want := termLexemes(untitled), termLexemes(picked); !slices.Equal(got, want) {
		t.Fatalf("with no title picked %v, want %v as with one", got, want)
	}
}

func TestRelatedTermsSayATextHoldsNoLexeme(t *testing.T) {
	t.Parallel()
	handler, _, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "EMPTY")
	for _, text := range []string{"", "   ", "the and of it"} {
		picked := pickTerms(t, srv, "EMPTY", text, core.RelatedExclusionForTest{})
		if !picked.NoLexemes || len(picked.Terms) != 0 {
			t.Fatalf("text %q picked %+v, want no lexemes", text, picked)
		}
	}
}

func TestRelatedTermsTokenizeATextAsADocumentVersionsVectorIsBuilt(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "ORDER")
	const inline = "al:::ask{#x} Which? :::pha_"
	document := testserver.CreateProjectDocument(t, handler, "ORDER", "run-notes.md",
		strings.Repeat("alpha_", 8)+inline+strings.Repeat("alpha_", 7)+"beta.example.com\n")
	testserver.RefreshTermStats(t, database, "ORDER")
	var markdown string
	var stored []string
	var alphas int
	if err := database.Pool.QueryRow(context.Background(), `
		select markdown, tsvector_to_array(search),
		       coalesce((select array_length(u.positions, 1) from unnest(search) u where u.lexeme = 'alpha'), 0)
		  from artifact_versions
		 where artifact_id = $1 order by number desc limit 1`, document.ID).Scan(&markdown, &stored, &alphas); err != nil {
		t.Fatalf("read the document's version: %v", err)
	}
	if !strings.Contains(markdown, inline) {
		t.Fatalf("stored markdown %q does not keep the inline block inside the run", markdown)
	}
	const host = "beta.example.com"
	if joined := strings.Repeat("alpha_", 16) + host; slices.Contains(stored, joined) || !slices.Contains(stored, host) || alphas != 16 {
		t.Fatalf("stored vector %v of %q, %d positions of alpha: want 16 of alpha and %q, and not %q, the run broken after its sixteenth segment",
			stored, markdown, alphas, host, joined)
	}

	picked := pickTerms(t, srv, "ORDER", markdown, core.RelatedExclusionForTest{})
	if term, ok := pickedTerm(picked, host); !ok || term.DF != 1 {
		t.Fatalf("picked %+v, want %q at df 1, the lexeme the stored vector holds", picked.Terms, host)
	}
	for _, lexeme := range termLexemes(picked) {
		if !slices.Contains(stored, lexeme) {
			t.Fatalf("picked %q, which the stored vector %v does not hold", lexeme, stored)
		}
	}
}
