//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func relatedTermsServer(t *testing.T) (http.Handler, *store.Store, *api.ServerForTest) {
	t.Helper()
	handler, database, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	return handler, database, served
}

func pickTerms(t *testing.T, srv *api.ServerForTest, project, text string, exclude core.RelatedExclusionForTest) core.RelatedTermsForTest {
	t.Helper()
	return pickTitledTerms(t, srv, project, text, text, exclude)
}

func pickTitledTerms(t *testing.T, srv *api.ServerForTest, project, text, title string, exclude core.RelatedExclusionForTest) core.RelatedTermsForTest {
	t.Helper()
	ctx := context.Background()
	apitest.DrainSearchItems(t, ctx, api.ServerDepsForTest(srv).Store)
	picked, err := api.ServerPickRelatedTermsForTest(srv, ctx, api.ServerDepsForTest(srv).Store.Pool, project, text, title, exclude, model.Actor{}, apitest.EveryProjectViewer, core.DropUnheldTermsForTest)
	if err != nil {
		t.Fatalf("pick related terms: %v", err)
	}
	return picked
}

func chooseAmong(items int, tf, df map[string]int) core.RelatedTermsForTest {
	candidates := make([]core.RelatedCandidateForTest, 0, len(tf))
	for lexeme, frequency := range tf {
		candidates = append(candidates, core.NewRelatedCandidateForTest(
			core.RelatedTermForTest{Lexeme: lexeme, DF: df[lexeme]}, frequency, "'"+lexeme+"'",
		))
	}
	return core.ChooseRelatedTermsForTest(candidates, items, core.DropUnheldTermsForTest)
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

func wordedRows(t *testing.T, database *store.Store, project string) int {
	t.Helper()
	ctx := context.Background()
	apitest.DrainSearchItems(t, ctx, database)
	var rows int
	if err := database.Pool.QueryRow(ctx,
		`select count(*) from search_items where project_key = $1 and length(search) > 0`, project).Scan(&rows); err != nil {
		t.Fatalf("count %s's rows of search_items that hold a word: %v", project, err)
	}
	return rows
}

func TestRelatedTermsCapAt25(t *testing.T) {
	t.Parallel()
	handler, _, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "CAP")
	var rare []string
	for index := range 30 {
		word := fmt.Sprintf("zorb%c%cvex", 'a'+index/26, 'a'+index%26)
		rare = append(rare, word)
		apitest.CreateSearchIssue(t, handler, "CAP", "Calibrate the "+word, "")
	}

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
	items := wordedRows(t, database, "COMMON")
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
	if picked.Items != items {
		t.Fatalf("items=%d, want %d", picked.Items, items)
	}
}

func TestRelatedTermsDropNumbersAndHexRuns(t *testing.T) {
	t.Parallel()
	handler, _, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "NOISE")
	title := "Rollout 20261027 broke at deadbeefcafe1234 on 1.2.3"
	apitest.CreateSearchIssue(t, handler, "NOISE", title, "")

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
	handler, _, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "OWN")
	source := apitest.CreateSearchIssue(t, handler, "OWN", "Quixotic rollout plan", "The quixotic part.")
	addIssueComment(t, handler, source, "Still quixotic.")
	apitest.CreateSearchIssue(t, handler, "OWN", "Gizmo inventory", "")

	unexcluded := pickTerms(t, srv, "OWN", "quixotic gizmo", core.RelatedExclusionForTest{})
	if term, ok := pickedTerm(unexcluded, "quixot"); !ok || term.DF != 3 {
		t.Fatalf("with nothing excluded picked %+v, want 'quixot' at df 3 (issue, spec, comment)", unexcluded.Terms)
	}
	excluded := pickTerms(t, srv, "OWN", "quixotic gizmo", *core.NewRelatedExclusionForTest(core.RelatedExclusionFieldsForTest{IssueKey: source}))
	if got := termLexemes(excluded); !slices.Equal(got, []string{"gizmo"}) {
		t.Fatalf("excluding %s picked %v, want only 'gizmo'", source, got)
	}
}

func TestRelatedTermsCountEveryItemTheIndexHoldsNow(t *testing.T) {
	t.Parallel()
	handler, _, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "PROBE")
	apitest.CreateSearchIssue(t, handler, "PROBE", "Harbour crane schedule", "")
	apitest.CreateSearchIssue(t, handler, "PROBE", "Flamingo enclosure", "")
	document := testserver.CreateProjectDocument(t, handler, "PROBE", "Island notes", "# Notes\nZanzibar ferries.\n")

	picked := pickTerms(t, srv, "PROBE", "flamingo pelican zanzibar crane", core.RelatedExclusionForTest{})
	for _, lexeme := range []string{"flamingo", "zanzibar"} {
		if term, ok := pickedTerm(picked, lexeme); !ok || term.DF != 1 {
			t.Fatalf("picked %+v, want %q at df 1", picked.Terms, lexeme)
		}
	}
	if _, ok := pickedTerm(picked, "pelican"); ok {
		t.Fatalf("picked %v, want no 'pelican': no item holds it", termLexemes(picked))
	}

	excluded := pickTerms(t, srv, "PROBE", "flamingo pelican zanzibar crane", *core.NewRelatedExclusionForTest(core.RelatedExclusionFieldsForTest{ArtifactID: document.ID}))
	if _, ok := pickedTerm(excluded, "zanzibar"); ok {
		t.Fatalf("excluding the document picked %v, want no 'zanzibar': only it holds the word", termLexemes(excluded))
	}
}

func TestRelatedTermsLeaveOutAWordOnlyAnOldDocumentVersionHolds(t *testing.T) {
	t.Parallel()
	handler, _, srv := relatedTermsServer(t)
	issue := apitest.CreateInteractionIssue(t, handler, "OLDV", "Range survey", "The herd crosses in spring.")
	for _, latest := range []string{"quagga", "zebra"} {
		testserver.UploadIssueDocument(t, handler, issue.Key, "field-notes.md", "# Field notes\n\nThe "+latest+" sightings in the north.\n")
		picked := pickTerms(t, srv, "OLDV", "quagga zebra", core.RelatedExclusionForTest{})
		if got := termLexemes(picked); !slices.Equal(got, []string{latest}) {
			t.Fatalf("picked %v, want %q alone, the word of the document's latest version", got, latest)
		}
	}
}

func TestRelatedTermsReadNoTermStatistics(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "STATS")
	apitest.CreateSearchIssue(t, handler, "STATS", "Lighthouse lens", "")
	apitest.CreateSearchIssue(t, handler, "STATS", "Beacon keeper rota", "")
	const text = "lighthouse beacon"
	before := pickTerms(t, srv, "STATS", text, core.RelatedExclusionForTest{})
	if got, want := termLexemes(before), []string{"beacon", "lighthous"}; !slices.Equal(got, want) {
		t.Fatalf("picked %v before the statistics are written, want %v", got, want)
	}

	apitest.SeedExec(t, database, "drop the project's statistics", `delete from search_term_stats where project_key = 'STATS'`)
	apitest.SeedExec(t, database, "drop the project's totals", `delete from search_term_totals where project_key = 'STATS'`)
	seedTermStats(t, database, "STATS", 100000, map[string]int{"lighthous": 40000, "beacon": 40000})
	after := pickTerms(t, srv, "STATS", text, core.RelatedExclusionForTest{})
	if !slices.Equal(after.Terms, before.Terms) || after.Items != before.Items {
		t.Fatalf("with statistics written the pick is %+v over %d items, want %+v over %d as before",
			after.Terms, after.Items, before.Terms, before.Items)
	}
}

// If this test fails because it is brittle, delete it.
func TestRelatedTermsHoldToTheMatchBudget(t *testing.T) {
	t.Parallel()
	picked := chooseAmong(100000,
		map[string]int{"alpha": 1, "bravo": 1, "charli": 1},
		map[string]int{"alpha": 2000, "bravo": 1500, "charli": 100})
	if got := termLexemes(picked); !slices.Equal(got, []string{"charli", "bravo"}) {
		t.Fatalf("picked %v, want charli and bravo (df 1,600) and not alpha, which would make 3,600", got)
	}
}

func TestRelatedTermsHoldToTheMatchBudgetOverTheProjectsItems(t *testing.T) {
	t.Parallel()
	handler, database, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "BUDGET")
	issue := apitest.CreateSearchIssue(t, handler, "BUDGET", "Harbour log", "")
	apitest.CreateSearchIssue(t, handler, "BUDGET", "Quokka", "")
	const comments, held, fits = 1500, 140, core.RelatedMatchBudgetForTest / 140
	var crowd []string
	for index := range fits + 1 {
		crowd = append(crowd, fmt.Sprintf("zorb%cvex", 'a'+index))
	}
	words := strings.Join(crowd, " ")
	apitest.SeedExec(t, database, "write the project's comments", `
		insert into comments (issue_key, author, body)
		select $1, '{"kind":"user","id":"alice"}', case when n <= $2::int then $3::text else 'Harbour entry' end
		  from generate_series(1, $4::int) n`, issue, held, words, comments)

	picked := pickTerms(t, srv, "BUDGET", strings.Repeat(words+" ", 5)+"quokka", core.RelatedExclusionForTest{})
	want := append(slices.Clone(crowd[:fits]), "quokka")
	if got := termLexemes(picked); !slices.Equal(got, want) {
		t.Fatalf("picked %v, want %v: %s, in %d items as each word before it is, would take the matches past %d, and quokka, in one, fits",
			got, want, crowd[fits], held, core.RelatedMatchBudgetForTest)
	}
	if sum := summedDF(picked); sum != fits*held+1 {
		t.Fatalf("the picked words' summed df = %d, want the %d items that hold each of %d words and the one that holds quokka", sum, held, fits)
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
	picked := chooseAmong(20000,
		map[string]int{"deploy": 30, "rollout": 20, "quokka": 1, "xanthan": 1},
		map[string]int{"deploy": 1800, "rollout": 1500, "quokka": 1, "xanthan": 2})
	if got, want := termLexemes(picked), []string{"deploy", "quokka", "xanthan"}; !slices.Equal(got, want) {
		t.Fatalf("picked %v, want %v: rollout (df 1,500) after deploy (1,800) passes 3,000 and is skipped", got, want)
	}
	if sum := summedDF(picked); sum > core.RelatedMatchBudgetForTest {
		t.Fatalf("chosen terms' summed df = %d, past the budget %d", sum, core.RelatedMatchBudgetForTest)
	}
}

func TestRelatedTermsSkipASingleWordPastTheMatchBudget(t *testing.T) {
	t.Parallel()
	picked := chooseAmong(100000,
		map[string]int{"alpha": 50, "quokka": 1, "xanthan": 1},
		map[string]int{"alpha": 5000, "quokka": 1, "xanthan": 2})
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
	handler, _, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "SURF")
	apitest.CreateSearchIssue(t, handler, "SURF", "Walrus migration", "")
	apitest.CreateSearchIssue(t, handler, "SURF", "Tundra survey", "")
	apitest.CreateSearchIssue(t, handler, "SURF", "Glacier survey", "")

	title := "Walruses on the move"
	text := title + "\nThey cross the tundra each spring."
	picked := pickTitledTerms(t, srv, "SURF", text, title, core.RelatedExclusionForTest{})
	walrus, pickedWalrus := pickedTerm(picked, "walrus")
	tundra, pickedTundra := pickedTerm(picked, "tundra")
	if !pickedWalrus || !pickedTundra || walrus.Surface != "Walruses" || tundra.Surface != "" {
		t.Fatalf("terms %+v, want walrus written 'Walruses' as the title has it and tundra, only in the spec, with no surface", picked.Terms)
	}
	untitled := pickTitledTerms(t, srv, "SURF", text, "", core.RelatedExclusionForTest{})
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

func pickIn(t *testing.T, srv *api.ServerForTest, project, text string, exclude core.RelatedExclusionForTest, who model.Actor, drop bool) core.RelatedTermsForTest {
	t.Helper()
	picked, err := api.ServerPickRelatedTermsForTest(srv, context.Background(), api.ServerDepsForTest(srv).Store.Pool, project, text, text, exclude, who, apitest.EveryProjectViewer, drop)
	if err != nil {
		t.Fatalf("pick the terms of %q in %s as %q: %v", text, project, who.ID, err)
	}
	return picked
}

func retitleIssue(t *testing.T, handler http.Handler, key, title string) {
	t.Helper()
	if retitled := apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"title": title}, "alice"); retitled.Code != http.StatusOK {
		t.Fatalf("retitle %s: status=%d body=%s", key, retitled.Code, retitled.Body.String())
	}
}

func requireQueuedIssue(t *testing.T, database *store.Store, key, lexeme string) {
	t.Helper()
	var queued, held bool
	if err := database.Pool.QueryRow(context.Background(), `
		select exists (select from search_items_queue where kind = 'issue' and item_id = $1),
		       coalesce((select search @@ quote_literal($2)::tsquery from search_items where kind = 'issue' and id = $1), false)`,
		key, lexeme).Scan(&queued, &held); err != nil {
		t.Fatalf("read whether %s is queued: %v", key, err)
	}
	if !queued || held {
		t.Fatalf("%s queued %t, its row of search_items holding %q %t: want it queued and its row without the word", key, queued, lexeme, held)
	}
}

// TestRelatedTermsAreTheKeptCountsLessTheCheckedIssuesRows: a pick counts each word as the kept
// counts do, less the checked issue's own rows of search_items, over every item of the project. The
// issue "Quixotic rollout plan" says "quixotic" on its row, its spec's and a comment's. A retitle
// that the search items worker has not taken changes no count; once the worker takes it, the words
// it added count, but not for a pick that leaves the issue out.
func TestRelatedTermsAreTheKeptCountsLessTheCheckedIssuesRows(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, _ := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "KEPT")
	source := apitest.CreateSearchIssue(t, handler, "KEPT", "Quixotic rollout plan", "The quixotic part.")
	addIssueComment(t, handler, source, "Still quixotic.")
	apitest.CreateSearchIssue(t, handler, "KEPT", "Quixotic gizmo inventory", "")
	apitest.DrainSearchItems(t, ctx, database)
	lexemes := []string{"gizmo", "quixot", "rollout", "zebu"}
	require := func(when, issueKey string, want map[string]int) {
		t.Helper()
		var items int
		if err := database.Pool.QueryRow(ctx, `select items from search_word_projects where project_key = 'KEPT' and not listed`).Scan(&items); err != nil {
			t.Fatalf("read KEPT's kept item count: %v", err)
		}
		kept := make(map[string]int)
		rows, err := database.Pool.Query(ctx, `
			select c.word, c.items - (select count(*) from search_items s
			                           where s.project_key = 'KEPT' and s.issue_key = $2 and c.word = any(tsvector_to_array(s.search)))
			  from search_word_counts c where c.project_key = 'KEPT' and c.word = any($1)`, lexemes, issueKey)
		if err != nil {
			t.Fatalf("read KEPT's kept word counts: %v", err)
		}
		var word string
		var count int
		if _, err := pgx.ForEachRow(rows, []any{&word, &count}, func() error { kept[word] = count; return nil }); err != nil {
			t.Fatalf("read KEPT's kept word counts: %v", err)
		}
		gotItems, got, err := core.ReadRelatedTermCountsForTest(ctx, database.Pool, "KEPT", lexemes, *core.NewRelatedExclusionForTest(core.RelatedExclusionFieldsForTest{IssueKey: issueKey}), model.Actor{}, apitest.EveryProjectViewer)
		if err != nil {
			t.Fatalf("%s, count the words without %q: %v", when, issueKey, err)
		}
		for _, lexeme := range lexemes {
			if got[lexeme] != want[lexeme] || kept[lexeme] != want[lexeme] {
				t.Errorf("%s, without %q %q counts %d and the kept counts less its rows are %d, want %d", when, issueKey, lexeme, got[lexeme], kept[lexeme], want[lexeme])
			}
		}
		if gotItems != items {
			t.Errorf("%s, without %q the project counts %d items, want the kept %d", when, issueKey, gotItems, items)
		}
	}
	every, others := map[string]int{"gizmo": 1, "quixot": 4, "rollout": 1}, map[string]int{"gizmo": 1, "quixot": 1}
	require("as the worker wrote the rows", "", every)
	require("as the worker wrote the rows", source, others)

	retitleIssue(t, handler, source, "Quixotic zebu plan")
	requireQueuedIssue(t, database, source, "zebu")
	require("with the retitle queued", "", every)
	require("with the retitle queued", source, others)

	apitest.DrainSearchItems(t, ctx, database)
	require("once the worker took the retitle", "", map[string]int{"gizmo": 1, "quixot": 4, "zebu": 1})
	require("once the worker took the retitle", source, others)
}

// TestRelatedTermsReadNothingOfAProjectTheReaderMayNotRead: a reader who may not read the project
// reads no count of it. bob reads OPEN and not VAULT, alice's private project: his picks of
// VAULT's own words, the related-item check's and the near-copy gate's, count no item and no word,
// while alice's count them.
func TestRelatedTermsReadNothingOfAProjectTheReaderMayNotRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, deps, srv := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	apitest.CreateSuggestionProject(t, handler, "OPEN")
	apitest.CreateSuggestionProject(t, handler, "VAULT")
	testserver.SeedMember(t, database, deps, "bob", "full", "")
	apitest.CreateSearchIssue(t, handler, "VAULT", "Vault ledger audit", "")
	apitest.CreateSearchIssue(t, handler, "VAULT", "Vault ledger rota", "")
	apitest.AccessWrite(t, database, "give VAULT to alice and make it private", func(tx pgx.Tx) error {
		by := model.Actor{Kind: "user", ID: "alice"}
		if _, _, err := access.SetOwner(ctx, tx, deps.Events, "VAULT", "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, deps.Events, "VAULT", model.ProjectPrivate, by)
		return err
	})
	apitest.DrainSearchItems(t, ctx, database)
	const text = "Vault ledger audit"
	pick := func(login string, drop bool) core.RelatedTermsForTest {
		t.Helper()
		viewer, err := access.Resolve(ctx, database.Pool, model.BrowserActor(login))
		if err != nil {
			t.Fatalf("resolve %s's projects: %v", login, err)
		}
		picked, err := api.ServerPickRelatedTermsForTest(srv, ctx, database.Pool, "VAULT", text, text, core.RelatedExclusionForTest{},
			model.Actor{Kind: "user", ID: login}, viewer, drop)
		if err != nil {
			t.Fatalf("pick VAULT's words as %s: %v", login, err)
		}
		return picked
	}
	if check := pick("bob", core.DropUnheldTermsForTest); len(check.Terms) != 0 || check.Items != 0 {
		t.Errorf("bob's check pick of VAULT's words = %+v over %d items, want none over none: he may read no row of VAULT", check.Terms, check.Items)
	}
	if gate := pick("bob", core.PriceUnheldTermsForTest); gate.Items != 0 || slices.ContainsFunc(gate.Terms, func(term core.RelatedTermForTest) bool { return term.DF != 1 }) {
		t.Errorf("bob's gate pick of VAULT's words = %+v over %d items, want every word priced at df 1 over none: he may read no row of VAULT", gate.Terms, gate.Items)
	}
	if readable := pick("alice", core.DropUnheldTermsForTest); len(readable.Terms) == 0 || readable.Items == 0 {
		t.Errorf("alice's pick of VAULT's words = %+v over %d items, want them counted: she reads VAULT", readable.Terms, readable.Items)
	}
}

// TestRelatedTermsCountAListedProjectLiveAndTheSameOnceTheWalkFillsIt: a project on the
// not-filled list is counted over search_items as it stands, since its kept counts hold none of
// its rows; once the walk has filled it, the kept counts give the same terms with the same df and
// idf over the same N, for the related-item check's pick and the near-copy gate's. Both N are of
// the rows that hold a word: the project's issues created without a spec each have an empty
// primary document, which holds none.
func TestRelatedTermsCountAListedProjectLiveAndTheSameOnceTheWalkFillsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	handler, database, srv := relatedTermsServer(t)
	apitest.CreateSuggestionProject(t, handler, "WALKED")
	for index := range 12 {
		apitest.CreateSearchIssue(t, handler, "WALKED", fmt.Sprintf("Lighthouse lamp %d", index), "")
	}
	apitest.CreateSearchIssue(t, handler, "WALKED", "Beacon keeper rota", "The beacon keeper logs each lamp.")
	apitest.CreateSearchIssue(t, handler, "WALKED", "Foghorn drill", "")
	apitest.DrainSearchItems(t, ctx, database)
	if err := database.RecountSearchWordCounts(ctx, "WALKED"); err != nil {
		t.Fatalf("list WALKED for a recount: %v", err)
	}
	if !apitest.SearchWordsListed(t, database, "WALKED") {
		t.Fatal("WALKED is off the not-filled list after its recount listed it")
	}
	const text = "lighthouse beacon keeper foghorn lamp"
	gate := model.Actor{Kind: "user", ID: "alice"}
	before := [2]core.RelatedTermsForTest{
		pickIn(t, srv, "WALKED", text, core.RelatedExclusionForTest{}, model.Actor{}, core.DropUnheldTermsForTest),
		pickIn(t, srv, "WALKED", text, core.RelatedExclusionForTest{}, gate, core.PriceUnheldTermsForTest),
	}
	if len(before[0].Terms) == 0 || before[0].Items != wordedRows(t, database, "WALKED") {
		t.Fatalf("the listed project's check pick = %+v over %d items, want terms over its rows that hold a word, counted live: its kept counts hold none",
			before[0].Terms, before[0].Items)
	}
	if _, err := database.FillSearchWordCounts(ctx, map[string]int{}); err != nil {
		t.Fatalf("walk search_items for the listed project: %v", err)
	}
	if apitest.SearchWordsListed(t, database, "WALKED") {
		t.Fatal("WALKED is still on the not-filled list after the walk")
	}
	after := [2]core.RelatedTermsForTest{
		pickIn(t, srv, "WALKED", text, core.RelatedExclusionForTest{}, model.Actor{}, core.DropUnheldTermsForTest),
		pickIn(t, srv, "WALKED", text, core.RelatedExclusionForTest{}, gate, core.PriceUnheldTermsForTest),
	}
	for index, name := range []string{"the check's pick", "the gate's pick"} {
		if !slices.Equal(after[index].Terms, before[index].Terms) || after[index].Items != before[index].Items {
			t.Errorf("%s from the kept counts = %+v over %d items, want %+v over %d as counted live before the walk",
				name, after[index].Terms, after[index].Items, before[index].Terms, before[index].Items)
		}
	}
}

const (
	termsOwnerOutsider = "erin@example.com"
	termsOwnerLimited  = "carol@example.com"
	termsOwnerAuthor   = apitest.BrokerTestPerson
)

var termsOwnerRoutes = []string{
	"POST /api/v1/issues",
	"POST /api/v2/issues",
	"GET /api/v1/projects/{key}/related",
	"POST /api/v1/projects/{key}/related",
	"POST /api/v2/projects/{key}/related-searches",
	"POST /api/v1/issues/{key}/asks",
	"POST /api/v1/artifacts/{id}/asks",
	"POST /api/v2/issues/{key}/asks",
	"POST /api/v2/artifacts/{id}/asks",
	"POST /api/v1/artifacts/{id}/edits",
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits",
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits",
	"POST /api/v2/artifacts/{id}/edits",
}

var termsOwnerEveryRouteRules = []store.OwnerRule{store.OwnerReadsAccess, store.OwnerFiltersIssueKeys, store.OwnerRecordsSessionUse}

func termsOwnerRig(t *testing.T) *testserver.PrivateProjectRig {
	t.Helper()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	testserver.SeedMember(t, rig.Database, rig.Deps, termsOwnerOutsider, "full", "")
	testserver.SeedMember(t, rig.Database, rig.Deps, termsOwnerLimited, "restricted", apitest.BrokerTestProject)
	return rig
}

func termsOwnerViewer(t *testing.T, rig *testserver.PrivateProjectRig, login string) model.Viewer {
	t.Helper()
	viewer, err := access.Resolve(t.Context(), rig.Database.Pool, model.BrowserActor(login))
	if err != nil {
		t.Fatalf("resolve what %s may read: %v", login, err)
	}
	return viewer
}

func termsOwnerSettle(t *testing.T, rig *testserver.PrivateProjectRig, listed bool) {
	t.Helper()
	ctx := t.Context()
	apitest.DrainSearchItems(t, ctx, rig.Database)
	if _, err := rig.Database.FillSearchWordCounts(ctx, map[string]int{}); err != nil {
		t.Fatalf("fill the kept word counts: %v", err)
	}
	if listed {
		if err := rig.Database.RecountSearchWordCounts(ctx, apitest.BrokerTestProject); err != nil {
			t.Fatalf("list %s for a recount: %v", apitest.BrokerTestProject, err)
		}
	}
	if got := apitest.SearchWordsListed(t, rig.Database, apitest.BrokerTestProject); got != listed {
		t.Fatalf("%s listed for a recount = %t, want %t", apitest.BrokerTestProject, got, listed)
	}
}

func termsOwnerFormat(picked core.RelatedTermsForTest) string {
	terms := make([]string, len(picked.Terms))
	for index, term := range picked.Terms {
		terms[index] = fmt.Sprintf("%s/%s df=%d idf=%.12f score=%.12f", term.Lexeme, term.Surface, term.DF, term.IDF, term.Score)
	}
	return fmt.Sprintf("items=%d text_lexemes=%d no_lexemes=%t search_query=%q terms=%v",
		picked.Items, picked.TextLexemes, picked.NoLexemes, picked.TSQuery, terms)
}

func termsOwnerPicked(t *testing.T, rig *testserver.PrivateProjectRig, viewer model.Viewer, text, title string, drop bool) string {
	t.Helper()
	picked, err := api.ServerPickRelatedTermsForTest(rig.Served, t.Context(), rig.Database.Pool, apitest.BrokerTestProject, text, title,
		core.RelatedExclusionForTest{}, model.Actor{}, viewer, drop)
	if err != nil {
		t.Fatalf("pick the terms of %q as the owner: %v", title, err)
	}
	return termsOwnerFormat(picked)
}

func termsOwnerCounts(t *testing.T, rig *testserver.PrivateProjectRig, viewer model.Viewer, lexemes []string) (int, map[string]int) {
	t.Helper()
	items, df, err := core.ReadRelatedTermCountsForTest(t.Context(), rig.Database.Pool, apitest.BrokerTestProject, lexemes,
		core.RelatedExclusionForTest{}, model.Actor{}, viewer)
	if err != nil {
		t.Fatalf("count %v: %v", lexemes, err)
	}
	return items, df
}

func termsOwnerStoreViewer(viewer model.Viewer) store.Viewer {
	return store.Viewer{Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open}
}

func termsOwnerRouteRules(route core.ApiRoute) []store.OwnerRule {
	return append(slices.Clone(termsOwnerEveryRouteRules), route.OwnerRules...)
}

func termsOwnerAsRequest(ctx context.Context, requests *store.Store, viewer model.Viewer, read func(context.Context, pgx.Tx) error) error {
	ctx = store.WithViewer(ctx, termsOwnerStoreViewer(viewer))
	return pgx.BeginFunc(ctx, requests.Pool, func(tx pgx.Tx) error {
		var role string
		if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil {
			return err
		}
		if role != store.RequestRole {
			return fmt.Errorf("the request transaction runs as %s, not as dispatch_app", role)
		}
		return read(ctx, tx)
	})
}

func termsOwnerOnRequests(ctx context.Context, rig *testserver.PrivateProjectRig, requests *store.Store, viewer model.Viewer, text, title string, drop bool) (core.RelatedTermsForTest, error) {
	var picked core.RelatedTermsForTest
	err := termsOwnerAsRequest(ctx, requests, viewer, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		picked, err = api.ServerPickRelatedTermsForTest(rig.Served, ctx, tx, apitest.BrokerTestProject, text, title,
			core.RelatedExclusionForTest{}, model.Actor{}, viewer, drop)
		return err
	})
	return picked, err
}

func termsOwnerRoutesByName(t *testing.T, rig *testserver.PrivateProjectRig) map[string]core.ApiRoute {
	t.Helper()
	routes := map[string]core.ApiRoute{}
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		routes[route.Method+" "+route.Pattern] = route
	}
	return routes
}

func termsOwnerCloseTables(t *testing.T, rig *testserver.PrivateProjectRig) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "close the word counts and the items to requests",
		`revoke all on search_word_counts, search_word_projects, search_items from dispatch_app`)
}

// TestTheTermsStepWeighsAsTheOwnerForEveryRouteThatPicks: the near-copy check and the related-item
// check weigh the words of their caller's text in tables that no request may read, as the owner,
// under the rule each route that reaches them declares. HOME holds a status comment that names an
// issue of PRIV on a line that alone holds one rare word and an issue of HOME on a line that alone
// holds another. While no project is private every open reader picks what the owner picks, byte for
// byte; the restricted reader of HOME, who reads the comment without its PRIV line, counts that
// line's word as none. Once PRIV is private, its reader still picks what the owner picks, and the
// readers who do not see PRIV count that word as none, on the kept counts and on the live count of a
// listed project alike. A document of PRIV holding the text's words changes no reader's pick; the
// control is the same document in HOME, which does. As dispatch_app with the tables closed, the pick
// under each route's rules answers what the owner's answers, and under the rules less this one the
// pick is refused.
func TestTheTermsStepWeighsAsTheOwnerForEveryRouteThatPicks(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := termsOwnerRig(t)
	home, priv := apitest.BrokerTestProject, apitest.PrivateTestProject
	for _, title := range []string{"Lantern wick rota", "Lantern glass rota", "Beacon keeper logbook", "Beacon keeper rota"} {
		rig.Issue(t, home, title, nil)
	}
	parent := rig.Issue(t, home, "Harbour parent", nil)
	visible := rig.Issue(t, home, "Harbour child", nil)
	hidden := rig.Issue(t, priv, "Quillfrond ledger", nil)
	testserver.StoreLegacyStatusComment(t, rig, parent, "Dispatch changed the issues below.\n\n"+
		"- "+hidden+" moved from `brindlemoss` to `done` (`include_children`)\n"+
		"- "+visible+" moved from `tallowmere` to `done` (`include_children`)")
	const title = "Lantern beacon"
	const text = "Lantern beacon keeper brindlemoss tallowmere quillfrond logbook"
	lexemes := []string{"lantern", "beacon", "keeper", "brindlemoss", "tallowmer", "quillfrond", "logbook"}
	server := apitest.EveryProjectViewer

	readers := func() map[string]model.Viewer {
		return map[string]model.Viewer{
			termsOwnerAuthor:   termsOwnerViewer(t, rig, termsOwnerAuthor),
			termsOwnerOutsider: termsOwnerViewer(t, rig, termsOwnerOutsider),
			termsOwnerLimited:  termsOwnerViewer(t, rig, termsOwnerLimited),
		}
	}
	requireCounts := func(when, login string, viewer model.Viewer, items int, want map[string]int) {
		t.Helper()
		got, df := termsOwnerCounts(t, rig, viewer, lexemes)
		if got != items {
			t.Errorf("%s: %s counts %d items, want %d", when, login, got, items)
		}
		for lexeme, count := range want {
			if df[lexeme] != count {
				t.Errorf("%s: %s counts %q in %d items, want %d (all counts %v)", when, login, lexeme, df[lexeme], count, df)
			}
		}
	}

	termsOwnerSettle(t, rig, false)
	everyItems, everyDF := termsOwnerCounts(t, rig, server, lexemes)
	if everyDF["brindlemoss"] != 1 || everyDF["tallowmer"] != 1 || everyDF["quillfrond"] != 0 {
		t.Fatalf("the owner's counts of HOME = %v: the fixture does not hold each status line's word once and the PRIV word not at all", everyDF)
	}
	public := readers()
	owner := termsOwnerPicked(t, rig, server, text, title, core.DropUnheldTermsForTest)
	for _, login := range []string{termsOwnerAuthor, termsOwnerOutsider} {
		if got := termsOwnerPicked(t, rig, public[login], text, title, core.DropUnheldTermsForTest); got != owner {
			t.Errorf("while nothing is private %s picks\n%s\nwant the owner's\n%s", login, got, owner)
		}
	}
	requireCounts("while nothing is private", termsOwnerLimited, public[termsOwnerLimited], everyItems,
		map[string]int{"brindlemoss": 0, "tallowmer": 1, "quillfrond": 0})

	rig.MakePrivate(t)
	for _, listed := range []bool{false, true} {
		termsOwnerSettle(t, rig, listed)
		when := fmt.Sprintf("with PRIV private and HOME listed %t", listed)
		private := readers()
		everyItems, _ = termsOwnerCounts(t, rig, server, lexemes)
		owner = termsOwnerPicked(t, rig, server, text, title, core.DropUnheldTermsForTest)
		if got := termsOwnerPicked(t, rig, private[termsOwnerAuthor], text, title, core.DropUnheldTermsForTest); got != owner {
			t.Errorf("%s: the reader of every project picks\n%s\nwant the owner's\n%s", when, got, owner)
		}
		for _, login := range []string{termsOwnerOutsider, termsOwnerLimited} {
			requireCounts(when, login, private[login], everyItems, map[string]int{"brindlemoss": 0, "tallowmer": 1, "quillfrond": 0})
		}
	}

	termsOwnerSettle(t, rig, false)
	outsider := termsOwnerViewer(t, rig, termsOwnerOutsider)
	before := termsOwnerPicked(t, rig, outsider, text, title, core.PriceUnheldTermsForTest)
	rig.Issue(t, priv, "Lantern beacon keeper logbook quillfrond", nil)
	termsOwnerSettle(t, rig, false)
	if got := termsOwnerPicked(t, rig, outsider, text, title, core.PriceUnheldTermsForTest); got != before {
		t.Errorf("an issue of PRIV changes the outsider's pick from\n%s\nto\n%s", before, got)
	}
	rig.Issue(t, home, "Lantern beacon keeper logbook quillfrond", nil)
	termsOwnerSettle(t, rig, false)
	if got := termsOwnerPicked(t, rig, outsider, text, title, core.PriceUnheldTermsForTest); got == before {
		t.Errorf("the same issue in HOME leaves the outsider's pick %s: this check cannot see a document change the pick", got)
	}

	final := readers()
	want := map[string]string{}
	for login, viewer := range final {
		want[login] = termsOwnerPicked(t, rig, viewer, text, title, core.DropUnheldTermsForTest)
	}
	requests := storetest.Request(t, rig.Database)
	termsOwnerCloseTables(t, rig)
	routes := termsOwnerRoutesByName(t, rig)
	for _, name := range termsOwnerRoutes {
		route, ok := routes[name]
		if !ok {
			t.Errorf("the route table holds no %s", name)
			continue
		}
		routeCtx := store.WithOwnerRules(ctx, name, termsOwnerRouteRules(route))
		for _, login := range slices.Sorted(maps.Keys(final)) {
			picked, err := termsOwnerOnRequests(routeCtx, rig, requests, final[login], text, title, core.DropUnheldTermsForTest)
			if err != nil {
				t.Errorf("%s as dispatch_app for %s: %v", name, login, err)
				continue
			}
			if got := termsOwnerFormat(picked); got != want[login] {
				t.Errorf("%s as dispatch_app for %s picks\n%s\nwant the owner's\n%s", name, login, got, want[login])
			}
		}
	}

	var heard atomic.Int64
	refusedCtx := testserver.ExpectUndeclaredRules(store.WithOwnerRules(ctx, "POST /api/v1/issues", termsOwnerEveryRouteRules), &heard)
	if _, err := termsOwnerOnRequests(refusedCtx, rig, requests, final[termsOwnerOutsider], text, title, core.DropUnheldTermsForTest); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Errorf("a pick under rules that leave out %q answered %v, want %v", store.OwnerWeighsRelatedTerms, err, store.ErrOwnerRuleNotDeclared)
	}
	if heard.Load() == 0 {
		t.Error("the guard of the run heard no refused owner rule from the pick under rules that leave it out")
	}
	poolCtx := store.WithViewer(store.WithOwnerRules(ctx, "POST /api/v1/projects/{key}/related", termsOwnerRouteRules(routes["POST /api/v1/projects/{key}/related"])),
		termsOwnerStoreViewer(final[termsOwnerOutsider]))
	picked, err := api.ServerPickRelatedTermsForTest(rig.Served, poolCtx, requests.Pool, home, text, title, core.RelatedExclusionForTest{}, model.Actor{}, final[termsOwnerOutsider], core.DropUnheldTermsForTest)
	if err != nil {
		t.Fatalf("the pick on the request pool itself: %v", err)
	}
	if got := termsOwnerFormat(picked); got != want[termsOwnerOutsider] {
		t.Errorf("the pick on the request pool itself answers\n%s\nwant the owner's\n%s", got, want[termsOwnerOutsider])
	}
}

// TestTheNearCopyCheckGetsPastItsTermsStepAsDispatchApp: the near-copy check of a create, on a server
// whose store is the request role's with the word counts closed, weighs its words, goes on to its
// score step and answers: it is made, and it names the issue of HOME with the create's title and text.
// The items stay open to requests, as they are until the keyword search leaves them, so the score step
// reads them under their rule. The server's queue worker runs, as in production, so the check reads no
// queue before its terms step. The test's request statements go to a recorder of its own, which the
// index check at the end of the binary does not judge: the score statement loses its indexes as
// dispatch_app, and an owner function for near copies is to replace it. The score step reads the
// create's project alone, so an issue of a project the reader does not see is not a candidate in any
// case, and this test makes none.
func TestTheNearCopyCheckGetsPastItsTermsStepAsDispatchApp(t *testing.T) {
	t.Parallel()
	ctx, sent := storetest.WithOwnRequestStatements(t.Context())
	rig := termsOwnerRig(t)
	home := apitest.BrokerTestProject
	for _, title := range []string{"Lantern wick rota", "Beacon keeper logbook"} {
		rig.Issue(t, home, title, nil)
	}
	const title, spec = "Lantern beacon keeper", "The lantern and the beacon keeper logbook."
	copied := rig.Issue(t, home, title, map[string]any{"spec": spec})
	termsOwnerSettle(t, rig, false)
	viewer := termsOwnerViewer(t, rig, termsOwnerOutsider)
	deps := rig.Served.Deps
	deps.Store = storetest.Request(t, rig.Database)
	deps.SearchItemsWorkerRuns = true
	storetest.RequireRoleOf(t, deps.Store, "before the near-copy check", store.RequestRole)
	served := testserver.DirectServer(deps)
	apitest.SeedExec(t, rig.Database, "close the word counts to requests", `revoke all on search_word_counts, search_word_projects from dispatch_app`)
	route := termsOwnerRoutesByName(t, rig)["POST /api/v1/issues"]
	gateCtx := store.WithOwnerRules(ctx, "POST /api/v1/issues", termsOwnerRouteRules(route))
	gateCtx = store.WithViewer(core.WithHeldViewerForTest(gateCtx, viewer), termsOwnerStoreViewer(viewer))
	gate := core.ServerDuplicateGateForTest(served.Server, gateCtx, model.Actor{Kind: "user", ID: termsOwnerOutsider}, home, title, spec, nil)
	if gate.NotMade != "" || gate.ReadStage != core.NearCopyStageScore {
		t.Fatalf("the near-copy check stopped at its %q step, not made %q, want it made past its score step: it cannot weigh its words as dispatch_app",
			gate.ReadStage, gate.NotMade)
	}
	if !slices.Contains(sent.Texts(), core.DuplicateScoreQueryForTest) {
		t.Errorf("the near-copy check sent no score statement as %s (%d statements): its score step did not run", store.RequestRole, len(sent.Texts()))
	}
	keys := make([]string, len(gate.Candidates))
	for index, candidate := range gate.Candidates {
		keys[index] = candidate.Key
	}
	if !slices.Contains(keys, copied) {
		t.Errorf("the near-copy check names %v, want %s, the issue of HOME with the create's title and text", keys, copied)
	}
}

// TestTheStoreTakesNoAuthorOnlyItemOfAKindTheTermsStepCounts: the terms step subtracts no item reserved
// for its author, because the store takes none of the kinds whose texts it counts. For each of issue,
// artifact, comment, ask and message the store's rule refuses visibility author, and a node write that
// asks for it on a comment is refused. The control is risk, a kind the store takes reserved for its
// author, which the same rule admits.
func TestTheStoreTakesNoAuthorOnlyItemOfAKindTheTermsStepCounts(t *testing.T) {
	t.Parallel()
	const leak = "the related check's and the near-copy check's word counts would then count its words for every reader of its project"
	comment := "41000000-0000-4000-8000-000000000001"
	for _, kind := range []string{graphstore.KindIssue, graphstore.KindArtifact, graphstore.KindComment, graphstore.KindAsk, graphstore.KindMessage} {
		var refused *graphstore.VisibilityNotAdmittedError
		if err := graphstore.CheckVisibilityAdmitted(kind, comment, graphstore.VisibilityAuthor); !errors.As(err, &refused) {
			t.Errorf("the store admits a %s reserved for its author (%v): %s", kind, err, leak)
		}
	}
	if err := graphstore.CheckVisibilityAdmitted(graphstore.KindRisk, "risk-1", graphstore.VisibilityAuthor); err != nil {
		t.Errorf("the store refuses a risk reserved for its author (%v): this check cannot see the store admit a kind", err)
	}
	rig := termsOwnerRig(t)
	node := graphstore.Node{
		Kind: graphstore.KindComment, ID: comment, Supertag: graphstore.KindComment, Visibility: graphstore.VisibilityAuthor,
		State: graphstore.StateLive, Project: apitest.BrokerTestProject, MadeAt: time.Now(),
		MadeBy: model.Actor{Kind: "user", ID: termsOwnerAuthor}, SourceEvent: graphstore.NoEvent,
	}
	err := pgx.BeginFunc(t.Context(), rig.Database.Pool, func(tx pgx.Tx) error {
		return graphstore.Write(t.Context(), tx, []graphstore.Node{node}, nil)
	})
	var refused *graphstore.VisibilityNotAdmittedError
	if !errors.As(err, &refused) {
		t.Errorf("the store's write of a comment reserved for its author answered %v, want it refused: %s", err, leak)
	}
}

// TestAConversationTextIsCountedUnderNoProject: a text of an agent's conversation has no project. Its
// message and its file reach no search item, and a comment on its file reaches one under no project,
// which no word count takes in. So the store counts such a text under no project, and no reader's terms
// step can count it. The control is a word of an issue of HOME, which HOME's counts take in once.
func TestAConversationTextIsCountedUnderNoProject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := termsOwnerRig(t)
	home := apitest.BrokerTestProject
	rig.Issue(t, home, "Brackenmoor survey", nil)
	const file = "42000000-0000-4000-8000-000000000001"
	author := `{"kind":"user","id":"` + termsOwnerAuthor + `"}`
	apitest.SeedExec(t, rig.Database, "seed a conversation's message", `insert into messages (target, author, body) values ($1, $2::jsonb, 'A message holds ombrequill')`,
		"person:"+termsOwnerOutsider, author)
	apitest.SeedExec(t, rig.Database, "seed a conversation's file", `insert into artifacts (id, session_id, slug, name, kind, created_by) values ($1::uuid, 'conversation', 'note', 'Note', 'doc', $2::jsonb)`,
		file, author)
	apitest.SeedExec(t, rig.Database, "seed the file's text", `insert into artifact_versions (artifact_id, number, markdown, authors) values ($1::uuid, 1, 'The file holds thornwick', '[]'::jsonb)`, file)
	apitest.SeedExec(t, rig.Database, "seed a comment on the file", `insert into comments (id, artifact_id, author, body) values (gen_random_uuid(), $1::uuid, $2::jsonb, 'A comment holds galdrenfell')`,
		file, author)
	termsOwnerSettle(t, rig, false)
	testserver.RefreshTermStatsPass(t, rig.Database, home)
	lexemeOf := func(word string) string {
		var lexeme string
		if err := rig.Database.Pool.QueryRow(ctx, `select (tsvector_to_array(to_tsvector('english', $1)))[1]`, word).Scan(&lexeme); err != nil {
			t.Fatalf("the lexeme of %q: %v", word, err)
		}
		return lexeme
	}
	stored := func(lexeme string) []string {
		rows, err := rig.Database.Pool.Query(ctx, `select s.kind || ' under ' || coalesce(s.project_key, 'no project') from search_items s where s.search @@ to_tsquery('simple', $1) order by 1`, lexeme)
		if err != nil {
			t.Fatalf("read the search items of %q: %v", lexeme, err)
		}
		items, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return items
	}
	counted := func(lexeme string) []string {
		rows, err := rig.Database.Pool.Query(ctx, `
			select 'search_word_counts ' || coalesce(project_key, 'no project') || ' ' || items from search_word_counts where word = $1
			union all
			select 'search_term_stats ' || coalesce(project_key, 'no project') || ' ' || ndoc from search_term_stats where lexeme = $1
			order by 1`, lexeme)
		if err != nil {
			t.Fatalf("read the counts of %q: %v", lexeme, err)
		}
		counts, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return counts
	}
	control := lexemeOf("brackenmoor")
	if got, want := counted(control), []string{"search_term_stats " + home + " 1", "search_word_counts " + home + " 1"}; !slices.Equal(got, want) {
		t.Fatalf("the word of an issue of HOME is counted %v, want %v: this check cannot see a count", got, want)
	}
	for word, want := range map[string][]string{"ombrequill": nil, "thornwick": nil, "galdrenfell": {"comment under no project"}} {
		lexeme := lexemeOf(word)
		if got := stored(lexeme); !slices.Equal(got, want) {
			t.Errorf("the conversation's %q stands in the search items %v, want %v", word, got, want)
		}
		if got := counted(lexeme); len(got) != 0 {
			t.Errorf("the conversation's %q is counted %v, want under no project", word, got)
		}
		for _, login := range []string{termsOwnerLimited, termsOwnerAuthor} {
			if _, df := termsOwnerCounts(t, rig, termsOwnerViewer(t, rig, login), []string{lexeme, control}); df[lexeme] != 0 || df[control] != 1 {
				t.Errorf("%s's terms step counts the conversation's %q %d times and the control %d times, want 0 and 1", login, word, df[lexeme], df[control])
			}
		}
	}
}

// TestAStatusLineOfAProjectWhoseKeyMakesNoWordCountsAsNoneForAReaderWhoDoesNotSeeIt: HOME holds a
// status comment that names an issue of THE, a private project whose key is an English stop word and
// so makes no word of its own, on a line that alone holds one rare word; an issue of PRIV, also
// private, on a line that alone holds another; and an issue of HOME on a line that alone holds a
// third. The reader who sees neither THE nor PRIV counts the word of each hidden line as none, not
// below none although the comment names both a project whose key makes a word and one whose key makes
// none, and the visible line's word as one, on the kept counts and on the live count of a listed
// project alike. The owner of both counts each word once, as the server's own read does, which holds
// no subtraction. Each reader counts the same as dispatch_app, with the word counts and the items
// closed, as on the owner's pool.
func TestAStatusLineOfAProjectWhoseKeyMakesNoWordCountsAsNoneForAReaderWhoDoesNotSeeIt(t *testing.T) {
	t.Parallel()
	rig := termsOwnerRig(t)
	home := apitest.BrokerTestProject
	termsOwnerCreateProject(t, rig, termsOwnerStopWordKey)
	for _, title := range []string{"Lantern wick rota", "Beacon keeper logbook"} {
		rig.Issue(t, home, title, nil)
	}
	parent := rig.Issue(t, home, "Harbour parent", nil)
	visible := rig.Issue(t, home, "Harbour child", nil)
	keyless := rig.Issue(t, termsOwnerStopWordKey, "Ledger kept apart", nil)
	keyed := rig.Issue(t, apitest.PrivateTestProject, "Ledger kept aside", nil)
	testserver.StoreLegacyStatusComment(t, rig, parent, "Dispatch changed the issues below.\n\n"+
		"- "+keyless+" moved from `gristmoor` to `done` (`include_children`)\n"+
		"- "+keyed+" moved from `brackwort` to `done` (`include_children`)\n"+
		"- "+visible+" moved from `tallowmere` to `done` (`include_children`)")
	termsOwnerMakePrivate(t, rig, termsOwnerStopWordKey)
	rig.MakePrivate(t)
	requests := storetest.Request(t, rig.Database)
	lexemes := []string{"lantern", "gristmoor", "brackwort", "tallowmer"}
	readers := map[string]model.Viewer{
		"the server":       apitest.EveryProjectViewer,
		termsOwnerAuthor:   termsOwnerViewer(t, rig, termsOwnerAuthor),
		termsOwnerOutsider: termsOwnerViewer(t, rig, termsOwnerOutsider),
	}
	every := map[string]int{"lantern": 1, "gristmoor": 1, "brackwort": 1, "tallowmer": 1}
	want := map[string]map[string]int{
		"the server":       every,
		termsOwnerAuthor:   every,
		termsOwnerOutsider: {"lantern": 1, "gristmoor": 0, "brackwort": 0, "tallowmer": 1},
	}
	for _, listed := range []bool{false, true} {
		termsOwnerSettle(t, rig, listed)
		if !listed {
			termsOwnerCloseTables(t, rig)
		}
		for _, name := range slices.Sorted(maps.Keys(readers)) {
			if _, df := termsOwnerCountsAsBoth(t, rig, requests, readers[name], lexemes); !maps.Equal(df, want[name]) {
				t.Errorf("with HOME listed %t %s counts %v, want %v", listed, name, df, want[name])
			}
		}
	}
}

// TestTheHiddenTextOfAStatusLineChangesNoCountOfAReaderWhoDoesNotSeeIt: three databases differ only
// in the one hidden line of a status comment in HOME. In the first its status name holds "issue", in
// the second it does not, and in the third the comment has no such line. The reader who does not see
// the line's project counts no word of that line in any of them, nor a word of a stand-in that names
// "an issue" in its place, so that reader's word counts and the picks of the related check and of the
// near-copy check are the same in all three databases: where the line names an issue of PRIV, whose
// key makes a word, and where it names an issue of THE, whose key makes none, each on the kept counts
// and on the live count of a listed HOME. The control is the reader of every project, who counts
// "issue" in the first database alone, and a word of an issue of HOME, which the other reader counts.
// Each count and each pick is the same as dispatch_app, with the word counts and the items closed, as
// on the owner's pool.
func TestTheHiddenTextOfAStatusLineChangesNoCountOfAReaderWhoDoesNotSeeIt(t *testing.T) {
	t.Parallel()
	const text, title = "The lantern issue rota", "Lantern issue"
	const issue = "issu"
	standIns := strings.Join([]string{contracts.DispatchStatusCommentHiddenRepair, contracts.DispatchStatusCommentHiddenIssue,
		contracts.DispatchStatusCommentHiddenMove, contracts.DispatchStatusCommentHiddenUnlink, contracts.DispatchStatusCommentHiddenBullet}, "\n")
	for _, path := range []struct {
		name, project string
		listed        bool
	}{
		{"a hidden key that makes a word", apitest.PrivateTestProject, false},
		{"a hidden key that makes no word", termsOwnerStopWordKey, false},
		{"a listed project with a hidden key that makes a word", apitest.PrivateTestProject, true},
		{"a listed project with a hidden key that makes no word", termsOwnerStopWordKey, true},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			seen := map[string][]string{}
			counted := map[string][]map[string]int{}
			var standInLexemes, lexemes []string
			for _, status := range []string{"issue-review", "review", ""} {
				rig := termsOwnerRig(t)
				home := apitest.BrokerTestProject
				for _, issueTitle := range []string{"Lantern wick rota", "Beacon keeper logbook"} {
					rig.Issue(t, home, issueTitle, nil)
				}
				parent := rig.Issue(t, home, "Harbour parent", nil)
				if path.project == termsOwnerStopWordKey {
					termsOwnerCreateProject(t, rig, path.project)
				}
				hidden := rig.Issue(t, path.project, "Ledger kept apart", nil)
				body := "Harbour ledger notes below."
				if status != "" {
					body += "\n\n- " + hidden + " moved from `" + status + "` to `done`"
				}
				testserver.StoreLegacyStatusComment(t, rig, parent, body)
				if path.project == termsOwnerStopWordKey {
					termsOwnerMakePrivate(t, rig, path.project)
				} else {
					rig.MakePrivate(t)
				}
				termsOwnerSettle(t, rig, path.listed)
				requests := storetest.Request(t, rig.Database)
				termsOwnerCloseTables(t, rig)
				if lexemes == nil {
					standInLexemes = termsOwnerLexemes(t, rig, standIns)
					lexemes = append([]string{"lantern", issue, "rota"}, standInLexemes...)
					slices.Sort(lexemes)
					lexemes = slices.Compact(lexemes)
				}
				for _, login := range []string{termsOwnerOutsider, termsOwnerAuthor} {
					viewer := termsOwnerViewer(t, rig, login)
					_, df := termsOwnerCountsAsBoth(t, rig, requests, viewer, lexemes)
					counted[login] = append(counted[login], df)
					seen[login] = append(seen[login], termsOwnerPickedAsBoth(t, rig, requests, viewer, text, title, core.DropUnheldTermsForTest)+"\n"+
						termsOwnerPickedAsBoth(t, rig, requests, viewer, text, title, core.PriceUnheldTermsForTest))
				}
			}
			if got := counted[termsOwnerAuthor]; got[0][issue] != got[1][issue]+1 || got[1][issue] != got[2][issue] {
				t.Fatalf("the reader of every project counts %q %d, %d and %d times in the three databases, want one more in the first: the databases do not differ in the hidden line",
					issue, got[0][issue], got[1][issue], got[2][issue])
			}
			got := counted[termsOwnerOutsider]
			for _, lexeme := range lexemes {
				if got[0][lexeme] != got[1][lexeme] || got[1][lexeme] != got[2][lexeme] {
					t.Errorf("the reader who does not see %s counts %q %d, %d and %d times beside a hidden line whose status holds %q, one whose status does not, and no hidden line: the hidden line changes the count",
						path.project, lexeme, got[0][lexeme], got[1][lexeme], got[2][lexeme], issue)
				}
			}
			for index, df := range got {
				for _, lexeme := range standInLexemes {
					if df[lexeme] != 0 {
						t.Errorf("in database %d the reader who does not see %s counts %q, a word of a stand-in of a hidden line, %d times, want 0", index+1, path.project, lexeme, df[lexeme])
					}
				}
				if df["lantern"] == 0 {
					t.Errorf("in database %d the reader who does not see %s counts %q, the word of an issue of HOME, 0 times: this check cannot see a count", index+1, path.project, "lantern")
				}
			}
			if got := seen[termsOwnerOutsider]; got[0] != got[1] || got[1] != got[2] {
				t.Errorf("the reader who does not see %s picks\n%s\nbeside a hidden line whose status holds %q,\n%s\nbeside one whose status does not and\n%s\nbeside no hidden line",
					path.project, got[0], issue, got[1], got[2])
			}
		})
	}
}

// TestAnExcludedIssuesHiddenStatusLineIsTakenOffOnce: HOME holds a status comment on an issue that
// names an issue of PRIV on a line that alone holds a rare word, and a second issue of HOME holds the
// same word. The related check of the first issue leaves out that issue's own items, the comment among
// them. The reader who does not see PRIV then counts the word once, for the second issue, on the kept
// counts and on the live count of a listed project alike: the comment's words are taken off once, as
// an item of the excluded issue, and not again as a line that reader does not see. The reader of every
// project and the server count the same. Each count is the same as dispatch_app, with the word counts
// and the items closed, as on the owner's pool.
func TestAnExcludedIssuesHiddenStatusLineIsTakenOffOnce(t *testing.T) {
	t.Parallel()
	rig := termsOwnerRig(t)
	home := apitest.BrokerTestProject
	for _, title := range []string{"Lantern wick rota", "Beacon keeper logbook", "Brackwort survey"} {
		rig.Issue(t, home, title, nil)
	}
	parent := rig.Issue(t, home, "Harbour parent", nil)
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Ledger kept apart", nil)
	testserver.StoreLegacyStatusComment(t, rig, parent, "Harbour ledger notes below.\n\n- "+hidden+" moved from `brackwort` to `done`")
	rig.MakePrivate(t)
	requests := storetest.Request(t, rig.Database)
	exclude := *core.NewRelatedExclusionForTest(core.RelatedExclusionFieldsForTest{IssueKey: parent})
	lexemes := []string{"brackwort", "lantern"}
	want := map[string]int{"brackwort": 1, "lantern": 1}
	readers := map[string]model.Viewer{
		"the server":       apitest.EveryProjectViewer,
		termsOwnerAuthor:   termsOwnerViewer(t, rig, termsOwnerAuthor),
		termsOwnerOutsider: termsOwnerViewer(t, rig, termsOwnerOutsider),
	}
	for _, listed := range []bool{false, true} {
		termsOwnerSettle(t, rig, listed)
		if !listed {
			if _, df := termsOwnerCounts(t, rig, apitest.EveryProjectViewer, lexemes); df["brackwort"] != 2 {
				t.Fatalf("the server counts %v with nothing left out, want brackwort twice: the fixture does not hold the word in the comment and in the second issue", df)
			}
			termsOwnerCloseTables(t, rig)
		}
		for _, name := range slices.Sorted(maps.Keys(readers)) {
			if _, df := termsOwnerCountsExcluding(t, rig, requests, readers[name], lexemes, exclude); !maps.Equal(df, want) {
				t.Errorf("with HOME listed %t and %s left out %s counts %v, want %v", listed, parent, name, df, want)
			}
		}
	}
}

// TestAStatusCommentCountsNoWordOfAStandIn: the text whose words a status comment gives to the word
// counts of a reader who does not see every project holds none of the stand-ins that this reader
// reads in place of a hidden part, on each line form: a bullet that moves, one that unlinks, a plain
// bullet, an intro and a repair line. The control is the shown text of the same comment, which holds
// a stand-in for each body that names an issue of HIDDEN and none for the body that names none.
func TestAStatusCommentCountsNoWordOfAStandIn(t *testing.T) {
	t.Parallel()
	_, database := testserver.NewTestHandlerWithStore(t)
	standIns := []string{contracts.DispatchStatusCommentHiddenRepair, contracts.DispatchStatusCommentHiddenIssue,
		contracts.DispatchStatusCommentHiddenMove, contracts.DispatchStatusCommentHiddenUnlink, contracts.DispatchStatusCommentHiddenBullet}
	viewer := access.VisibilityArgument(model.Viewer{Sees: []string{"TEST"}})
	for _, body := range []struct {
		form, text string
		hidden     bool
	}{
		{"bullets that move and unlink", "Dispatch changed the issues below, because alice's status change of TEST-1 passed `include_children`.\n\n" +
			"- HIDDEN-2 moved from `triage` to `done` (`include_children`)\n" +
			"- HIDDEN-3 removed from TEST-1 (`unlink_children`)\n" +
			"- TEST-2 moved from `todo` to `done` (`include_children`)\n", true},
		{"an intro with a key", "Dispatch moved this issue from `todo` to `done` with HIDDEN-2, because alice's status change of HIDDEN-2 passed `include_children`.", true},
		{"an intro of an unlink", "Dispatch removed this issue from HIDDEN-2, because alice's status change of TEST-1 passed `unlink_children`.", true},
		{"intros of a move and a reopen", "Dispatch moved this issue because HIDDEN-2 below it is open.\nDispatch reopened TEST-2 with HIDDEN-3", true},
		{"plain bullets", "- HIDDEN-2\n- HIDDEN-3 did an unrecognized step\n- not an issue key\n\nUnrelated with HIDDEN-4.", true},
		{"a repair line of a move", "Dispatch's parent status rule (R24): HIDDEN-2, in work, is under this issue, so Dispatch moved it from `todo` to `in_progress`.", true},
		{"a repair line of an unlink", "Dispatch's parent status rule (R24): HIDDEN-2 is done and this issue is not, so Dispatch removed the link. This issue keeps its status, its labels and the issues under it.", true},
		{"a repair line of a key alone", "Dispatch's parent status rule (R24): HIDDEN-2", true},
		{"a repair line of a visible key", "Dispatch's parent status rule (R24): TEST-2, in work, is under this issue, so Dispatch moved it from `todo` to `in_progress`.", false},
	} {
		var shown, counted string
		if err := database.Pool.QueryRow(t.Context(), `select `+refs.StatusCommentProjectedSQL("$1::text", "$2")+`, `+refs.StatusCommentCountedSQL("$1::text", "$2"),
			body.text, viewer).Scan(&shown, &counted); err != nil {
			t.Fatalf("project %s: %v", body.form, err)
		}
		added := func(text string) []string {
			var found []string
			for _, standIn := range standIns {
				if strings.Contains(text, standIn) && !strings.Contains(body.text, standIn) {
					found = append(found, standIn)
				}
			}
			return found
		}
		if got := added(counted); len(got) != 0 {
			t.Errorf("the counted text of %s is %q: it holds the stand-ins %q", body.form, counted, got)
		}
		if got := added(shown); (len(got) != 0) != body.hidden {
			t.Errorf("the shown text of %s is %q, with the stand-ins %q, want stand-ins %t: the control does not see the hidden part", body.form, shown, got, body.hidden)
		}
	}
}

// TestAMessageForEveryProjectCountsAsNoneForAReaderWhoDoesNotSeeEveryProject: an issue of HOME holds a
// notice that an older build wrote for the readers of every project, of an event it did not deliver,
// and a reply that quotes the notice and so is for those readers too. The reader restricted to HOME
// reads neither, so counts the word of each as none and each as none of the project's items; once PRIV
// is private the open reader who does not see PRIV counts the same, on the kept counts and on the live
// count of a listed project alike. The reader of every project counts what the server counts. The
// control is a word of an issue of HOME, which every reader counts once. Each reader counts the same as
// dispatch_app, with the word counts and the items closed, as on the owner's pool.
func TestAMessageForEveryProjectCountsAsNoneForAReaderWhoDoesNotSeeEveryProject(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := termsOwnerRig(t)
	home := apitest.BrokerTestProject
	for _, title := range []string{"Lantern wick rota", "Beacon keeper logbook", "Cindermoss survey"} {
		rig.Issue(t, home, title, nil)
	}
	rig.Issue(t, apitest.PrivateTestProject, "Ledger kept apart", nil)
	notice := rig.Issue(t, home, "Harbour notices", nil)
	const noticeID, replyID = "43000000-0000-4000-8000-000000000001", "43000000-0000-4000-8000-000000000002"
	apitest.SeedExec(t, rig.Database, "a notice of an event an older build did not deliver",
		`insert into messages (id, issue_key, author, body) values ($1::uuid, $2, '{"kind":"system","id":"dispatch-outbox"}', 'Dispatch did not deliver 1 event: ashfernel.')`,
		noticeID, notice)
	apitest.SeedExec(t, rig.Database, "a reply that quotes the notice",
		`insert into messages (id, issue_key, author, body, in_reply_to, replies_to_quote)
		 values ($1::uuid, $2, jsonb_build_object('kind', 'user', 'id', $3::text), 'Seen, wrenmalt.', $4::uuid, 'Dispatch did not deliver')`,
		replyID, notice, termsOwnerAuthor, noticeID)
	lexemes := []string{"ashfernel", "wrenmalt", "cindermoss", "lantern"}
	requests := storetest.Request(t, rig.Database)
	termsOwnerSettle(t, rig, false)
	var forEvery int
	if err := rig.Database.Pool.QueryRow(ctx, `select count(*) from search_items where kind = 'message' and id = any($1::text[]) and $2 = any(target_project_keys)`,
		[]string{noticeID, replyID}, store.EveryProjectTarget).Scan(&forEvery); err != nil || forEvery != 2 {
		t.Fatalf("%d of the 2 messages are indexed for the readers of every project (%v), want both", forEvery, err)
	}
	termsOwnerCloseTables(t, rig)
	check := func(when string, hidden map[string]bool) {
		t.Helper()
		serverItems, serverDF := termsOwnerCountsAsBoth(t, rig, requests, apitest.EveryProjectViewer, lexemes)
		if serverDF["ashfernel"] != 1 || serverDF["wrenmalt"] != 1 || serverDF["cindermoss"] != 1 || serverDF["lantern"] != 1 {
			t.Fatalf("%s: the server counts %v, want each word once: the fixture does not hold the notice, the reply and the control", when, serverDF)
		}
		for _, login := range []string{termsOwnerAuthor, termsOwnerOutsider, termsOwnerLimited} {
			items, df := termsOwnerCountsAsBoth(t, rig, requests, termsOwnerViewer(t, rig, login), lexemes)
			wantItems, want := serverItems, map[string]int{"ashfernel": 1, "wrenmalt": 1, "cindermoss": 1, "lantern": 1}
			if hidden[login] {
				wantItems, want["ashfernel"], want["wrenmalt"] = serverItems-2, 0, 0
			}
			if items != wantItems || !maps.Equal(df, want) {
				t.Errorf("%s: %s counts %d items and %v, want %d items and %v", when, login, items, df, wantItems, want)
			}
		}
	}
	check("while nothing is private", map[string]bool{termsOwnerLimited: true})
	rig.MakePrivate(t)
	for _, listed := range []bool{false, true} {
		termsOwnerSettle(t, rig, listed)
		check(fmt.Sprintf("with PRIV private and HOME listed %t", listed), map[string]bool{termsOwnerOutsider: true, termsOwnerLimited: true})
	}
}

const termsOwnerStopWordKey = "THE"

func termsOwnerCreateProject(t *testing.T, rig *testserver.PrivateProjectRig, key string) {
	t.Helper()
	if created := rig.AsPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": key, "name": key}); created.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", key, created.Code, created.Body.String())
	}
}

func termsOwnerMakePrivate(t *testing.T, rig *testserver.PrivateProjectRig, key string) {
	t.Helper()
	ctx := t.Context()
	by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
	apitest.AccessWrite(t, rig.Database, "make "+key+" private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(ctx, tx, rig.Deps.Events, key, apitest.BrokerTestPerson, by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(ctx, tx, rig.Deps.Events, key, model.ProjectPrivate, by)
		return err
	})
}

type termsOwnerFunction struct {
	signature, name string
	types           []string
}

var termsOwnerFunctionName = regexp.MustCompile(`count|term|word|lexeme|stat|search`)

var termsOwnerKnownLeaks = map[string]string{
	"search_condition_words(tsquery,integer,interval)": "the BM25 read of the release before dispatch_search_condition_words calls it with the caller's rights; it goes with that release",
}

func termsOwnerValues(typ, word, viewer string) []string {
	quote := func(value string) string { return "'" + strings.ReplaceAll(value, "'", "''") + "'" }
	switch typ {
	case "text", "character varying", "name":
		return []string{quote(word) + "::" + typ, quote(apitest.BrokerTestProject) + "::" + typ, quote(apitest.PrivateTestProject) + "::" + typ}
	case "text[]", "character varying[]":
		return []string{"array[" + quote(word) + "]::" + typ}
	case "tsquery":
		return []string{"to_tsquery('simple', " + quote(word) + ")"}
	case "tsvector":
		return []string{"to_tsvector('english', " + quote(word) + ")"}
	case "jsonb", "json":
		return []string{quote(viewer) + "::" + typ}
	case "integer", "bigint", "smallint", "numeric", "real", "double precision":
		return []string{"100::" + typ}
	case "boolean":
		return []string{"true", "false"}
	case "timestamp with time zone":
		return []string{"now()"}
	}
	return []string{"null::" + typ}
}

func termsOwnerCalls(function termsOwnerFunction, word, viewer string) ([]string, bool) {
	calls, cut := []string{""}, false
	for index, typ := range function.types {
		var next []string
		for _, call := range calls {
			for _, value := range termsOwnerValues(typ, word, viewer) {
				if index > 0 {
					next = append(next, call+", "+value)
				} else {
					next = append(next, value)
				}
			}
		}
		calls = next
		if len(calls) > 81 {
			calls, cut = calls[:81], true
		}
	}
	for index, call := range calls {
		calls[index] = `select coalesce(string_agg(r::text, '|' order by r::text), '<none>') from public.` +
			pgx.Identifier{function.name}.Sanitize() + `(` + call + `) as r`
	}
	return calls, cut
}

func termsOwnerAnswer(t *testing.T, ctx context.Context, tx pgx.Tx, call, word string) string {
	t.Helper()
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("take a savepoint before %s: %v", call, err)
	}
	defer func() { _ = savepoint.Rollback(ctx) }()
	var answer string
	if err := savepoint.QueryRow(ctx, call).Scan(&answer); err != nil {
		var failure *pgconn.PgError
		if errors.As(err, &failure) {
			return "error " + failure.Code
		}
		return "error"
	}
	return strings.ReplaceAll(answer, word, "WORD")
}

// TestNoFunctionARequestMayCallTellsWhetherAWordOfAHiddenTextIsHeld: dispatch_app may execute no
// function, of those whose names speak of counts, terms, words, lexemes, statistics or search, that
// answers otherwise for a word that stands only in a text its caller may not read than for a word
// that stands nowhere. The functions come from the catalogue, so a function added later is called
// too; an immutable one reads no table and is left out. Each is called with every argument this test
// can make for its types, up to 81 sets of them, twice for each word, and a function whose answer
// differs between two calls with one word fails the test, since this test cannot judge it. The hidden
// words stand on a status line of HOME that names an issue of PRIV, a line the caller does not read in
// a comment it reads, and in an issue of PRIV, which the caller does not read. The store admits both.
// A function that termsOwnerKnownLeaks names is called and logged, not judged. The control is a word
// of an issue of HOME: some function answers for it otherwise than for a word that stands nowhere, so
// the calls reach what is stored.
func TestNoFunctionARequestMayCallTellsWhetherAWordOfAHiddenTextIsHeld(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := termsOwnerRig(t)
	home, priv := apitest.BrokerTestProject, apitest.PrivateTestProject
	parent := rig.Issue(t, home, "Harbour ledger parent", nil)
	rig.Issue(t, home, "Quillfrond survey", nil)
	hidden := rig.Issue(t, priv, "Marrowfen survey", nil)
	testserver.StoreLegacyStatusComment(t, rig, parent, "Dispatch changed the issues below.\n\n"+
		"- "+hidden+" moved from `vexmarrow` to `done` (`include_children`)")
	rig.MakePrivate(t)
	termsOwnerSettle(t, rig, false)
	testserver.RefreshTermStatsPass(t, rig.Database, home)
	testserver.RefreshTermStatsPass(t, rig.Database, priv)
	for word, project := range map[string]string{"vexmarrow": home, "marrowfen": priv, "quillfrond": home} {
		var stored int
		if err := rig.Database.Pool.QueryRow(ctx, `select count(*) from search_items where project_key = $1 and search @@ to_tsquery('simple', $2)`,
			project, word).Scan(&stored); err != nil || stored != 1 {
			t.Fatalf("%s holds %q in %d items (%v), want 1: the fixture does not hold the word", project, word, stored, err)
		}
	}

	viewer := termsOwnerViewer(t, rig, termsOwnerOutsider)
	argument := string(access.VisibilityArgument(viewer))
	requests := storetest.Request(t, rig.Database)
	readCtx := store.WithViewer(ctx, termsOwnerStoreViewer(viewer))
	tx, err := requests.Pool.BeginTx(readCtx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the caller's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	var role string
	if err := tx.QueryRow(readCtx, `select current_user::text`).Scan(&role); err != nil || role != store.RequestRole {
		t.Fatalf("the caller's transaction runs as %q (%v), want dispatch_app", role, err)
	}
	if _, err := tx.Exec(readCtx, `set local statement_timeout = '10s'`); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.Query(readCtx, `
		select p.oid::regprocedure::text, p.proname::text, array(select format_type(a, null) from unnest(p.proargtypes) a)::text[]
		  from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		 where n.nspname = 'public' and p.prokind = 'f' and p.pronargs > 0
		   and p.prorettype not in ('trigger'::regtype, 'event_trigger'::regtype, 'internal'::regtype)
		   and not exists (select from unnest(p.proargtypes) a where a in ('internal'::regtype, 'anyelement'::regtype, 'anyarray'::regtype))
		   and p.provolatile <> 'i' and has_function_privilege(p.oid, 'execute')
		   and p.proname ~ $1
		 order by 1`, termsOwnerFunctionName.String())
	if err != nil {
		t.Fatalf("list the functions the caller may execute: %v", err)
	}
	var functions []termsOwnerFunction
	for rows.Next() {
		var function termsOwnerFunction
		if err := rows.Scan(&function.signature, &function.name, &function.types); err != nil {
			t.Fatal(err)
		}
		functions = append(functions, function)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(functions) == 0 {
		t.Fatal("UNKNOWN: the catalogue lists no function the caller may execute whose name speaks of counts, terms or words")
	}

	const nowhere = "zentharpel"
	tells := func(function termsOwnerFunction, word string) (bool, bool) {
		heldCalls, cut := termsOwnerCalls(function, word, argument)
		nowhereCalls, _ := termsOwnerCalls(function, nowhere, argument)
		if cut && word == "quillfrond" {
			t.Logf("%s takes more sets of arguments than %d; it is called with the first %d", function.signature, len(heldCalls), len(heldCalls))
		}
		differs := false
		for index := range heldCalls {
			first, second := termsOwnerAnswer(t, readCtx, tx, heldCalls[index], word), termsOwnerAnswer(t, readCtx, tx, nowhereCalls[index], nowhere)
			again, secondAgain := termsOwnerAnswer(t, readCtx, tx, heldCalls[index], word), termsOwnerAnswer(t, readCtx, tx, nowhereCalls[index], nowhere)
			if first != again || second != secondAgain {
				return false, true
			}
			if first != second {
				differs = true
			}
		}
		return differs, false
	}
	var reached []string
	for _, function := range functions {
		if differs, unstable := tells(function, "quillfrond"); unstable {
			t.Errorf("%s answers two calls with one word differently, so this test cannot tell whether it answers for a hidden word", function.signature)
			continue
		} else if differs {
			reached = append(reached, function.signature)
		}
		for word, where := range map[string]string{"vexmarrow": "a status line of HOME that names an issue of PRIV", "marrowfen": "an issue of PRIV"} {
			differs, unstable := tells(function, word)
			if reason, known := termsOwnerKnownLeaks[function.signature]; known {
				t.Logf("%s, a known leak (%s), answers for a word that stands only in %s otherwise than for a word that stands nowhere: %t", function.signature, reason, where, differs)
				continue
			}
			if unstable {
				t.Errorf("%s answers two calls with the word of %s differently, so this test cannot tell whether it answers for a hidden word", function.signature, where)
			} else if differs {
				t.Errorf("dispatch_app may execute %s, and it answers for a word that stands only in %s otherwise than for a word that stands nowhere", function.signature, where)
			}
		}
	}
	t.Logf("called %d functions; the visible word reached %v", len(functions), reached)
	if len(reached) == 0 {
		t.Error("no function answers for the word of an issue of HOME otherwise than for a word that stands nowhere: the calls do not reach what is stored, so this test cannot see a hidden word either")
	}
}

// TestEveryRouteThatPicksRelatedTermsDeclaresTheirRule: each route whose handler reaches the terms
// step declares the rule it runs under, and no other route does.
func TestEveryRouteThatPicksRelatedTermsDeclaresTheirRule(t *testing.T) {
	t.Parallel()
	_, _, _, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{})
	declared := map[string]bool{}
	for _, route := range api.ServerRoutesForTest(served) {
		if slices.Contains(route.OwnerRules, store.OwnerWeighsRelatedTerms) {
			declared[route.Method+" "+route.Pattern] = true
		}
	}
	for _, name := range termsOwnerRoutes {
		if !declared[name] {
			t.Errorf("%s reaches the terms step and does not declare %q", name, store.OwnerWeighsRelatedTerms)
		}
		delete(declared, name)
	}
	if len(declared) > 0 {
		t.Errorf("routes that do not reach the terms step declare %q: %v", store.OwnerWeighsRelatedTerms, slices.Sorted(maps.Keys(declared)))
	}
}

// TestTheTermsStepCostsAsManyHiddenStatusLinesAsItSubtracts measures the terms step's reads in HOME, a project of 5,000
// visible comments that each hold one of 4,000 made-up words, beside 0 and 1,000 status comments that each name an issue
// of PRIV on a line of their own. PRIV and THE are private, and THE's key makes no word, so the other reader's read takes
// each part of its subtraction. It reads the words of five texts: a short one with a word that each hidden status line
// holds, a short one with every word of a hidden status line, a short one with none of their words, and the 4,000
// made-up words with and without that word. It reads the kept counts, and the live counts once HOME is listed. It reads
// as dispatch_app, as the routes do, for the other reader, for the reader of every project and for the server's own
// viewer, and as the owner with the server's statement alone, which holds no subtraction and switches no role. For each
// read it logs the fastest of five, the planning and execution times of its statement from explain (analyze, summary)
// and the plan. It holds every read of search_items to an index, but for the live total, which counts each worded item of
// the project, and it holds the rows that the other reader's kept read takes into its subtraction of hidden status
// lines: each hidden line for a text that holds their word, and none for a text that holds none.
func TestTheTermsStepCostsAsManyHiddenStatusLinesAsItSubtracts(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := termsOwnerRig(t)
	home := apitest.BrokerTestProject
	parent := rig.Issue(t, home, "Harbour ledger parent", nil)
	for _, title := range []string{"Lantern beacon rota", "Lantern beacon logbook", "Keeper lantern logbook"} {
		rig.Issue(t, home, title, nil)
	}
	hidden := rig.Issue(t, apitest.PrivateTestProject, "Ledger kept apart", nil)
	rig.MakePrivate(t)
	termsOwnerCreateProject(t, rig, termsOwnerStopWordKey)
	termsOwnerMakePrivate(t, rig, termsOwnerStopWordKey)
	made := termsOwnerMadeUpWords(4000)
	termsOwnerSeedComments(t, rig, parent, "A visible harbour note", made, 5000)
	long := termsOwnerLexemes(t, rig, strings.Join(made, " "))
	if len(long) != len(made) {
		t.Fatalf("the %d made-up words make %d words, want one each", len(made), len(long))
	}
	line := "- " + hidden + " moved from `vexmarrow` to `done` (`include_children`)"
	const held, every, none = "a word the hidden lines hold", "every word of a hidden line", "no word the hidden lines hold"
	const longHeld, longNone = "4,000 words, one the hidden lines hold", "4,000 words, none the hidden lines hold"
	texts := map[string][]string{
		held:     {"lantern", "beacon", "keeper", "rota", "logbook", "vexmarrow"},
		every:    append(termsOwnerLexemes(t, rig, line), "lantern"),
		none:     {"lantern", "beacon", "keeper", "rota", "logbook"},
		longHeld: append(slices.Clone(long), "vexmarrow"),
		longNone: long,
	}
	holdsHidden := map[string]bool{held: true, every: true, longHeld: true}
	requests := storetest.Request(t, rig.Database)
	routeCtx := store.WithOwnerRules(ctx, "POST /api/v1/issues", append(slices.Clone(termsOwnerEveryRouteRules), store.OwnerWeighsRelatedTerms))
	const other = "the other reader as dispatch_app"
	readers := map[string]func() model.Viewer{
		other: func() model.Viewer { return termsOwnerViewer(t, rig, termsOwnerOutsider) },
		"the reader of every project as dispatch_app": func() model.Viewer { return termsOwnerViewer(t, rig, termsOwnerAuthor) },
		"the server as dispatch_app":                  func() model.Viewer { return apitest.EveryProjectViewer },
	}
	seeded := 0
	for _, size := range []int{0, 1000} {
		for ; seeded < size; seeded++ {
			testserver.StoreLegacyStatusComment(t, rig, parent, "Dispatch changed the issues below.\n\n"+line)
		}
		for _, listed := range []bool{false, true} {
			termsOwnerSettle(t, rig, listed)
			apitest.SeedExec(t, rig.Database, "analyze the seeded tables", `analyze comments, graph_nodes, search_items, search_word_counts`)
			path, marker, mode := "kept", termsOwnerKeptMarker, []any{pgx.QueryExecModeCacheDescribe}
			if listed {
				path, marker, mode = "live", termsOwnerLiveMarker, nil
			}
			reads := map[string]func() error{}
			statements := map[string]termsOwnerStatement{}
			textOf := map[string]string{}
			for text, lexemes := range texts {
				for name, viewerOf := range readers {
					viewer := viewerOf()
					reads[text+", "+name] = func() error { return termsOwnerCountsOnRequests(routeCtx, requests, viewer, lexemes) }
					statements[text+", "+name] = termsOwnerTracedStatement(t, rig, viewer, lexemes, marker)
					textOf[text+", "+name] = text
				}
				base := text + ", the server's statement alone as the owner"
				statement := termsOwnerTracedStatement(t, rig, apitest.EveryProjectViewer, lexemes, marker)
				statements[base] = statement
				textOf[base] = text
				reads[base] = func() error {
					return pgx.BeginFunc(ctx, rig.Database.Pool, func(tx pgx.Tx) error {
						rows, err := tx.Query(ctx, statement.sql, append(slices.Clone(mode), statement.arguments...)...)
						if err != nil {
							return err
						}
						rows.Close()
						return rows.Err()
					})
				}
			}
			for _, name := range slices.Sorted(maps.Keys(reads)) {
				var fastest time.Duration
				for range 5 {
					start := time.Now()
					if err := reads[name](); err != nil {
						t.Fatalf("%s read beside %d hidden status lines, %s: %v", path, size, name, err)
					}
					if took := time.Since(start); fastest == 0 || took < fastest {
						fastest = took
					}
				}
				explained := termsOwnerExplain(t, rig, statements[name].sql, statements[name].arguments)
				t.Logf("%s, %d hidden status lines, %s: fastest of five reads %s; planning %.3f ms, execution %.3f ms\n%s",
					path, size, name, fastest, explained.planning, explained.execution, explained.plan)
				for within, scans := range explained.wholeScans {
					if !listed || within != "total" {
						t.Errorf("beside %d hidden status lines the %s read of %s scans search_items whole %d times in %q:\n%s", size, path, name, scans, within, explained.plan)
					}
				}
				if listed || !strings.HasSuffix(name, other) {
					continue
				}
				want := 0
				if holdsHidden[textOf[name]] {
					want = size
				}
				if rows, ok := explained.cteRows["unread"]; !ok || rows != want {
					t.Errorf("beside %d hidden status lines the kept read of %s takes %d hidden status lines into its subtraction (step found %t), want %d",
						size, name, rows, ok, want)
				}
			}
		}
	}
}

const (
	termsOwnerKeptMarker = "changed (lexeme, delta)"
	termsOwnerLiveMarker = "select null::text, t.items from total t"
)

func termsOwnerMadeUpWords(count int) []string {
	const letters = "bcdfghjklmnpqrstvwxz"
	words := make([]string, count)
	for index := range words {
		word, n := []byte("zq"), index
		for range 3 {
			word = append(word, letters[n%len(letters)])
			n /= len(letters)
		}
		words[index] = string(word)
	}
	return words
}

func termsOwnerLexemes(t *testing.T, rig *testserver.PrivateProjectRig, text string) []string {
	t.Helper()
	var lexemes []string
	if err := rig.Database.Pool.QueryRow(t.Context(), `select tsvector_to_array(to_tsvector('english', $1))`, text).Scan(&lexemes); err != nil {
		t.Fatalf("the words of the made-up text: %v", err)
	}
	return lexemes
}

func termsOwnerCountsOnRequests(ctx context.Context, requests *store.Store, viewer model.Viewer, lexemes []string) error {
	return termsOwnerAsRequest(ctx, requests, viewer, func(ctx context.Context, tx pgx.Tx) error {
		_, _, err := core.ReadRelatedTermCountsForTest(ctx, tx, apitest.BrokerTestProject, lexemes, core.RelatedExclusionForTest{}, model.Actor{}, viewer)
		return err
	})
}

func termsOwnerRequestContext(t *testing.T) context.Context {
	return store.WithOwnerRules(t.Context(), "POST /api/v1/issues", append(slices.Clone(termsOwnerEveryRouteRules), store.OwnerWeighsRelatedTerms))
}

func termsOwnerCountsExcluding(t *testing.T, rig *testserver.PrivateProjectRig, requests *store.Store, viewer model.Viewer, lexemes []string, exclude core.RelatedExclusionForTest) (int, map[string]int) {
	t.Helper()
	items, df, err := core.ReadRelatedTermCountsForTest(t.Context(), rig.Database.Pool, apitest.BrokerTestProject, lexemes, exclude, model.Actor{}, viewer)
	if err != nil {
		t.Fatalf("count %v: %v", lexemes, err)
	}
	var requestItems int
	var requestDF map[string]int
	err = termsOwnerAsRequest(termsOwnerRequestContext(t), requests, viewer, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		requestItems, requestDF, err = core.ReadRelatedTermCountsForTest(ctx, tx, apitest.BrokerTestProject, lexemes, exclude, model.Actor{}, viewer)
		return err
	})
	if err != nil {
		t.Fatalf("count %v as dispatch_app: %v", lexemes, err)
	}
	if requestItems != items || !maps.Equal(requestDF, df) {
		t.Errorf("as dispatch_app the counts are %d items and %v, want the owner's %d items and %v", requestItems, requestDF, items, df)
	}
	return items, df
}

func termsOwnerCountsAsBoth(t *testing.T, rig *testserver.PrivateProjectRig, requests *store.Store, viewer model.Viewer, lexemes []string) (int, map[string]int) {
	t.Helper()
	return termsOwnerCountsExcluding(t, rig, requests, viewer, lexemes, core.RelatedExclusionForTest{})
}

func termsOwnerPickedAsBoth(t *testing.T, rig *testserver.PrivateProjectRig, requests *store.Store, viewer model.Viewer, text, title string, drop bool) string {
	t.Helper()
	owner := termsOwnerPicked(t, rig, viewer, text, title, drop)
	picked, err := termsOwnerOnRequests(termsOwnerRequestContext(t), rig, requests, viewer, text, title, drop)
	if err != nil {
		t.Fatalf("pick the terms of %q as dispatch_app: %v", title, err)
	}
	if got := termsOwnerFormat(picked); got != owner {
		t.Errorf("as dispatch_app the pick of %q is\n%s\nwant the owner's\n%s", title, got, owner)
	}
	return owner
}

func termsOwnerSeedComments(t *testing.T, rig *testserver.PrivateProjectRig, parent, body string, words []string, count int) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "seed visible comments", `
		with made as (
			insert into comments (id, issue_key, author, body, node_kind, node_address, created_at)
			select g.id, $1, jsonb_build_object('kind', 'user', 'id', $2::text), $3::text || ' ' || ($7::text[])[1 + g.n % cardinality($7::text[])],
			       'comment', g.id::text, now()
			  from (select gen_random_uuid() as id, n from generate_series(1, $4::int) n) g
			returning id
		)
		insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event, project_key)
		select 'comment', m.id::text, 'comment', 'project', 'live', '{}'::jsonb, now(), jsonb_build_object('kind', 'user', 'id', $2::text), $5::bigint, $6::text
		  from made m`, parent, termsOwnerAuthor, body, count, graphstore.NoEvent, apitest.BrokerTestProject, words)
}

type termsOwnerStatement struct {
	sql       string
	arguments []any
}

type termsOwnerTracer struct {
	marker    string
	mu        sync.Mutex
	statement termsOwnerStatement
}

func (tracer *termsOwnerTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, tracer.marker) {
		arguments := slices.DeleteFunc(slices.Clone(data.Args), func(argument any) bool {
			_, mode := argument.(pgx.QueryExecMode)
			return mode
		})
		tracer.mu.Lock()
		tracer.statement = termsOwnerStatement{sql: data.SQL, arguments: arguments}
		tracer.mu.Unlock()
	}
	return ctx
}

func (*termsOwnerTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func termsOwnerTracedStatement(t *testing.T, rig *testserver.PrivateProjectRig, viewer model.Viewer, lexemes []string, marker string) termsOwnerStatement {
	t.Helper()
	ctx := store.WithOwnerRules(t.Context(), "POST /api/v1/issues", []store.OwnerRule{store.OwnerWeighsRelatedTerms})
	tracer := &termsOwnerTracer{marker: marker}
	config := rig.Database.Pool.Config().Copy()
	if config.ConnConfig.Tracer != nil {
		config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, tracer)
	} else {
		config.ConnConfig.Tracer = tracer
	}
	pool, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open the traced pool: %v", err)
	}
	defer pool.Close()
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		_, _, err := core.ReadRelatedTermCountsForTest(ctx, tx, apitest.BrokerTestProject, lexemes, core.RelatedExclusionForTest{}, model.Actor{}, viewer)
		return err
	}); err != nil {
		t.Fatalf("count on the traced pool: %v", err)
	}
	tracer.mu.Lock()
	defer tracer.mu.Unlock()
	if tracer.statement.sql == "" {
		t.Fatalf("the traced pool sent no statement holding %q", marker)
	}
	return tracer.statement
}

type termsOwnerPlanNode struct {
	Type     string               `json:"Node Type"`
	Relation string               `json:"Relation Name"`
	Subplan  string               `json:"Subplan Name"`
	Rows     float64              `json:"Actual Rows"`
	Loops    float64              `json:"Actual Loops"`
	Plans    []termsOwnerPlanNode `json:"Plans"`
}

func (node termsOwnerPlanNode) cteRows(rows map[string]int) {
	if name, ok := strings.CutPrefix(node.Subplan, "CTE "); ok {
		rows[name] = int(node.Rows*node.Loops + 0.5)
	}
	for _, below := range node.Plans {
		below.cteRows(rows)
	}
}

func (node termsOwnerPlanNode) wholeScans(within string, scans map[string]int) {
	if name, ok := strings.CutPrefix(node.Subplan, "CTE "); ok {
		within = name
	}
	if node.Type == "Seq Scan" && node.Relation == "search_items" && node.Loops > 0 {
		scans[within]++
	}
	for _, below := range node.Plans {
		below.wholeScans(within, scans)
	}
}

type termsOwnerExplained struct {
	planning, execution float64
	plan                string
	cteRows             map[string]int
	wholeScans          map[string]int
}

func termsOwnerExplain(t *testing.T, rig *testserver.PrivateProjectRig, statement string, arguments []any) termsOwnerExplained {
	t.Helper()
	ctx := t.Context()
	explained := termsOwnerExplained{planning: -1, execution: -1, cteRows: map[string]int{}, wholeScans: map[string]int{}}
	for range 5 {
		var raw []byte
		if err := rig.Database.Pool.QueryRow(ctx, "explain (analyze, summary, format json) "+statement, arguments...).Scan(&raw); err != nil {
			t.Fatalf("explain the terms step's statement: %v", err)
		}
		var answer []struct {
			Planning  float64            `json:"Planning Time"`
			Execution float64            `json:"Execution Time"`
			Plan      termsOwnerPlanNode `json:"Plan"`
		}
		if err := json.Unmarshal(raw, &answer); err != nil || len(answer) != 1 {
			t.Fatalf("read the explained times from %s: %v", raw, err)
		}
		if explained.planning < 0 || answer[0].Planning < explained.planning {
			explained.planning = answer[0].Planning
		}
		if explained.execution < 0 || answer[0].Execution < explained.execution {
			explained.execution = answer[0].Execution
		}
		answer[0].Plan.cteRows(explained.cteRows)
		explained.wholeScans = map[string]int{}
		answer[0].Plan.wholeScans("the statement's own rows", explained.wholeScans)
	}
	rows, err := rig.Database.Pool.Query(ctx, "explain (analyze, summary, buffers) "+statement, arguments...)
	if err != nil {
		t.Fatalf("explain the terms step's statement as text: %v", err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the explained plan: %v", err)
	}
	explained.plan = strings.Join(lines, "\n")
	return explained
}
