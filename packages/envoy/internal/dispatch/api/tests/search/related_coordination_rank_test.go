//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/explaintest"
)

var relatedRankOracleQuery = `
with q as (select $1::tsquery as tsq, $6::jsonb as viewer),
term_weights as (
  select quote_literal(w.lexeme)::tsquery as tq, w.idf, w.at from unnest($3::text[], $4::float8[]) with ordinality w(lexeme, idf, at)
)
select s.kind, s.id, (select sum(w.idf order by w.at) from term_weights w where s.search @@ w.tq) as r
  from search_items s, q
 where ` + core.SearchBM25LabelForTest(core.SearchOneProjectForTest) + ` and s.search @@ q.tsq
   and ` + core.SearchBM25OwnerFilterForTest(core.SearchOneProjectForTest, core.SearchViewerForTest) + `
   and ` + refs.VisibleEnd(core.SearchRowKinds, "s.node_kind", "s.node_id", true, "$5")

func relatedRankTerm(k int) string { return fmt.Sprintf("rq%c%cz", 'a'+k%26, 'a'+k/26) }

func relatedRankSpec(item, filler int, terms []int, times int) string {
	words := make([]string, 0, filler+len(terms)*times)
	for index := range filler {
		words = append(words, fmt.Sprintf("f%dq%d", item, index))
	}
	for at, term := range terms {
		for repeat := range times {
			place := (at*997 + repeat*131) % len(words)
			words = slices.Insert(words, place, relatedRankTerm(term))
		}
	}
	return strings.Join(words, " ")
}

// TestTheKeywordMatchRanksAsTheRankThatReadEachVectorOncePerLexeme holds the check's keyword match
// (relatedKeywordMatchesQuery), whose rank sums the idf of the chosen lexemes a row holds from one
// probe of the index for each and reads no row's vector, to the coordination read from each row's
// stored vector (relatedRankOracleQuery), on texts with the most terms the picker chooses, 25: the
// same rows, each with the same rank to the last bit, so the same order and the same ties. Each
// item is an issue with a spec, which search_items holds as two rows, the issue's and its spec's.
// Two of the issues are twins, the same title and spec, whose specs' rows tie, and items holding
// the same words different times tie too. The idf of each lexeme is a fraction of its own, so a
// sum taken in another order than the lexemes' differs in its last bits.
func TestTheKeywordMatchRanksAsTheRankThatReadEachVectorOncePerLexeme(t *testing.T) {
	t.Parallel()
	const project = "RANK"
	ctx := context.Background()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	apitest.CreateSuggestionProject(t, handler, project)

	every := make([]int, core.RelatedTermLimitForTest)
	for k := range every {
		every[k] = k
	}
	items := []struct {
		title string
		terms []int
		times int
	}{
		{"Every chosen word", every, 1},
		{"Every chosen word, often", every, 4},
		{"Twin of the first half", every[:13], 2},
		{"Twin of the first half", every[:13], 2},
		{"The second half", every[12:], 1},
		{"Every third word", []int{0, 3, 6, 9, 12, 15, 18, 21, 24}, 3},
		{"Three words", []int{7, 11, 19}, 1},
		{"One word", []int{24}, 6},
	}
	titles, specs := make([]string, len(items)), make([]string, len(items))
	for index, item := range items {
		titles[index] = item.title + " " + relatedRankTerm(item.terms[0])
		specs[index] = relatedRankSpec(index, 3000, item.terms, item.times)
	}
	specs[3] = specs[2]
	seedRelatedRankItems(t, database, project, titles, specs)
	apitest.DrainThenAnalyze(t, ctx, database, "analyze")

	picked := core.RelatedTermsForTest{}
	quoted := make([]string, core.RelatedTermLimitForTest)
	total := 0.0
	for k := range core.RelatedTermLimitForTest {
		idf := 2 + 1/float64(k+3)
		picked.Terms = append(picked.Terms, core.RelatedTermForTest{Lexeme: relatedRankTerm(k), IDF: idf})
		quoted[k] = "'" + relatedRankTerm(k) + "'"
		total += idf
	}
	picked.TSQuery = strings.Join(quoted, " | ")

	matches := testserver.RelatedMatchesOver(t, database, project, apitest.EveryProjectViewer, picked)
	ids := *core.RelatedMatchesIdsForTest(&matches)
	kinds := *core.RelatedMatchesKindsForTest(&matches)
	matchedRanks := *core.RelatedMatchesRanksForTest(&matches)
	got := map[string]float64{}
	for index, id := range ids {
		got[kinds[index]+" "+id] = matchedRanks[index]
	}
	rows, err := database.Pool.Query(ctx, relatedRankOracleQuery, core.RelatedMatchArgumentsForTest(project, apitest.EveryProjectViewer, picked)...)
	if err != nil {
		t.Fatalf("rank the rows by the coordination their vectors hold: %v", err)
	}
	want := map[string]float64{}
	for rows.Next() {
		var kind, id string
		var rank float64
		if err := rows.Scan(&kind, &id, &rank); err != nil {
			t.Fatalf("scan the oracle's row: %v", err)
		}
		want[kind+" "+id] = rank
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the oracle's rows: %v", err)
	}

	if len(want) != 2*len(items) {
		t.Fatalf("the oracle ranked %d rows, want the %d rows of the %d items, each holding a chosen word", len(want), 2*len(items), len(items))
	}
	holdsEvery, ties := 0, 0
	ranks := map[uint64]int{}
	for row, rank := range want {
		if rank >= total {
			holdsEvery++
		}
		ranks[math.Float64bits(rank)]++
		have, found := got[row]
		switch {
		case !found:
			t.Errorf("the match leaves out %s, which the oracle ranks %v", row, rank)
		case math.Float64bits(have) != math.Float64bits(rank):
			t.Errorf("the match ranks %s %v (%016x), the oracle %v (%016x)", row, have, math.Float64bits(have), rank, math.Float64bits(rank))
		}
	}
	for row, rank := range got {
		if _, found := want[row]; !found {
			t.Errorf("the match ranks %s %v, which the oracle does not answer", row, rank)
		}
	}
	for _, count := range ranks {
		if count > 1 {
			ties++
		}
	}
	if holdsEvery == 0 || ties == 0 {
		t.Fatalf("the oracle ranked %d rows holding all %d words and %d ranks shared by more than one row, want at least one of each, or the comparison decides nothing about 25 terms or about ties: %v",
			holdsEvery, core.RelatedTermLimitForTest, ties, want)
	}
}

func seedRelatedRankItems(t *testing.T, database *store.Store, project string, titles, specs []string) {
	t.Helper()
	apitest.SeedExec(t, database, "the ranked issues", `
		insert into issues (key, project_key, number, title, status, created_by, rank)
		select $1::text || '-' || (1000 + n), $1, 1000 + n, title, 'todo', '{"kind":"user","id":"alice"}', 'Z' || (1000 + n)
		  from unnest($2::text[]) with ordinality as fixture(title, n)`, project, titles)
	apitest.SeedExec(t, database, "their specs", `
		insert into artifacts (project_key, issue_key, slug, name, kind, is_primary, created_by)
		select $1, $1::text || '-' || (1000 + n), 'spec-' || n, 'Spec ' || n || '.md', 'doc', true, '{"kind":"user","id":"alice"}'
		  from generate_series(1, $2::int) n`, project, len(specs))
	apitest.SeedExec(t, database, "the specs' text", `
		insert into artifact_versions (artifact_id, number, markdown, authors)
		select a.id, 1, fixture.spec, '[]'
		  from unnest($2::text[]) with ordinality as fixture(spec, n)
		  join artifacts a on a.project_key = $1 and a.issue_key = $1::text || '-' || (1000 + fixture.n) and a.is_primary`, project, specs)
}

// TestTheKeywordMatchProbesTheWordIndexOnEveryRun runs the check's keyword match as a check runs it
// (relatedMatchKeywords on the server's pool) over the plan corpus, where one project of 3,000
// issues and sixty smaller ones make Postgres price a project it is not told of at a sixty-first of
// the rows (seedNearCopyPlanCorpus), and holds the match's plan on every run to reading search_items
// only by probes of its word index (requireSearchItemsReadByWordProbes).
// Each spec's 16 filler words keep about nine rows of search_items a page, near the
// production-sized seed's 9.8: a generic plan of a match that joins its words to the rows reads so
// dense a table whole. The pool prepares every statement it sends, and Postgres may run a prepared
// statement's sixth and later runs under the generic plan it keeps: so one connection runs the match
// seven times as the server's pool does, and one keeps generic plans whatever they cost.
//
// Negative control: the match where no bitmap scan may run reads search_items another way and fails
// the check.
func TestTheKeywordMatchProbesTheWordIndexOnEveryRun(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	started := time.Now()
	seedKeywordProbeCorpus(t, database)
	t.Logf("keyword seed wall %s", time.Since(started))
	captureKeywordProbeRows(t, database)
	picked := core.RelatedTermsForTest{}
	quoted := make([]string, 0, 4)
	for k := range 4 {
		lexeme := apitest.NearCopyPlanWord(k)
		picked.Terms = append(picked.Terms, core.RelatedTermForTest{Lexeme: lexeme, IDF: 2 + 1/float64(k+3)})
		quoted = append(quoted, "'"+lexeme+"'")
	}
	picked.TSQuery = strings.Join(quoted, " | ")

	matches := func(t *testing.T, runs int, settings ...string) []json.RawMessage {
		t.Helper()
		plans := &apitest.ReportedPlans{Sent: apitest.SentAs(core.RelatedKeywordMatchesQueryForTest)}
		explaining := apitest.ExplainedStore(t, ctx, database, plans.Notice, settings...)
		ran := make([]json.RawMessage, 0, runs)
		for run := 1; run <= runs; run++ {
			found, err := core.RelatedMatchKeywordsForTest(ctx, explaining.Pool, apitest.NearCopyPlanProject, apitest.EveryProjectViewer, picked)
			if err != nil {
				t.Fatalf("run %d of the match: %v", run, err)
			}
			captureKeywordProbeMatches(t, database, settings, run, &found)
			if len(*core.RelatedMatchesIdsForTest(&found)) == 0 {
				t.Fatalf("run %d of the match found no row, so its plan reads nothing the check could judge", run)
			}
			reported := plans.Take(t)
			if len(reported) != 1 {
				t.Fatalf("run %d reported %d plans of the match, want the one it ran", run, len(reported))
			}
			ran = append(ran, reported[0])
		}
		return ran
	}
	unprobed := matches(t, 1, "set enable_bitmapscan = off")[0]
	explaintest.RequireControlFails(t, "the match planned with bitmap scans off", "the control",
		"a run that probes the word index from one that reads search_items another way", unprobed, func(tb testing.TB) {
			apitest.RequireSearchItemsReadByWordProbes(tb, "the plan with bitmap scans off", unprobed)
		})
	for run, plan := range matches(t, 7) {
		apitest.RequireSearchItemsReadByWordProbes(t, fmt.Sprintf("run %d of the match on a connection as the server's pool keeps it", run+1), plan)
	}
	generic := matches(t, 1, "set plan_cache_mode = force_generic_plan")[0]
	apitest.RequireSearchItemsReadByWordProbes(t, "the match on a connection whose cached plans are generic", generic)
}

func seedKeywordProbeCorpus(t *testing.T, database *store.Store) {
	t.Helper()
	triggers := []struct{ table, name string }{
		{"issues", "issues_embeddings_enqueue"},
		{"issues", "search_coverage_issues_rows"},
		{"artifacts", "search_coverage_artifacts_rows"},
		{"artifact_versions", "artifact_versions_issue_embeddings_enqueue"},
		{"artifact_versions", "search_coverage_artifact_versions_rows"},
	}
	setTriggers := func(state string) {
		t.Helper()
		for _, trigger := range triggers {
			apitest.SeedExec(t, database, state+" "+trigger.name,
				"alter table "+trigger.table+" "+state+" trigger "+trigger.name)
		}
	}
	setTriggers("disable")
	apitest.SeedNearCopyPlanCorpus(t, database, 16)
	setTriggers("enable")
}

func keywordProbeOutput(t *testing.T, name string) *os.File {
	t.Helper()
	dir := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if dir == "" {
		t.Fatal("the runner did not provide TEST_UNDECLARED_OUTPUTS_DIR")
	}
	out, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func captureKeywordProbeRows(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	queries := []struct {
		name, sql string
		rows      int
	}{
		{"projects", `select (to_jsonb(p) - 'created_at')::text from projects p order by p.key`, 61},
		{"issues", `select jsonb_build_array(i.key, i.project_key, i.number, i.title, i.status, i.created_by, i.rank, i.search::text)::text
			from issues i order by i.key`, 3620},
		{"artifacts", `select jsonb_build_array(a.project_key, a.slug, a.issue_key, a.name, a.kind, a.is_primary, a.created_by,
				a.session_id, a.ref_key is not null)::text
			from artifacts a order by a.project_key, a.slug`, 3620},
		{"versions", `select jsonb_build_array(a.project_key, a.slug, v.number, v.markdown, v.authors, v.search::text,
				d.number, d.search::text, d.created_at = v.created_at)::text
			from artifact_versions v join artifacts a on a.id = v.artifact_id
			left join document_search d on d.artifact_id = a.id order by a.project_key, a.slug, v.number`, 3620},
		{"search-items", `select jsonb_build_array(s.kind, case when s.kind = 'document' then a.slug else s.id end,
				s.project_key, s.issue_key, s.author, s.node_kind,
				case when s.kind = 'document' then s.node_id = a.ref_key else s.node_id = i.key end,
				s.written_at = coalesce(d.created_at, i.created_at), s.name, s.text, s.search::text)::text
			from search_items s left join artifacts a on s.kind = 'document' and a.id::text = s.id
			left join document_search d on d.artifact_id = a.id left join issues i on i.key = s.issue_key
			order by s.kind, s.project_key, s.issue_key, a.slug, s.name`, 7240},
	}
	for _, q := range queries {
		out := keywordProbeOutput(t, q.name+".jsonl")
		rows, err := database.Pool.Query(ctx, q.sql)
		if err != nil {
			t.Fatalf("read %s: %v", q.name, err)
		}
		count := 0
		for rows.Next() {
			var row string
			if err := rows.Scan(&row); err != nil {
				rows.Close()
				t.Fatalf("scan %s: %v", q.name, err)
			}
			if _, err := fmt.Fprintln(out, row); err != nil {
				rows.Close()
				t.Fatalf("write %s: %v", q.name, err)
			}
			count++
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read all %s: %v", q.name, err)
		}
		if err := out.Close(); err != nil {
			t.Fatal(err)
		}
		if count != q.rows {
			t.Fatalf("captured %d rows of %s, want %d", count, q.name, q.rows)
		}
		t.Logf("captured %d rows of %s", count, q.name)
	}
	var pages int
	if err := database.Pool.QueryRow(ctx, `select pg_relation_size('search_items') / current_setting('block_size')::int`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	t.Logf("7240 search items fill %d heap pages", pages)
}

func captureKeywordProbeMatches(t *testing.T, database *store.Store, settings []string, run int, found *core.RelatedMatchesForTest) {
	t.Helper()
	ids := *core.RelatedMatchesIdsForTest(found)
	kinds := *core.RelatedMatchesKindsForTest(found)
	ranks := *core.RelatedMatchesRanksForTest(found)
	rows, err := database.Pool.Query(context.Background(), `select id::text, slug from artifacts`)
	if err != nil {
		t.Fatal(err)
	}
	slugs := map[string]string{}
	for rows.Next() {
		var id, slug string
		if err := rows.Scan(&id, &slug); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		slugs[id] = slug
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	tokens := make([]string, 0, len(ids))
	for i, id := range ids {
		if kinds[i] == "document" {
			slug, found := slugs[id]
			if !found {
				t.Fatalf("no artifact slug for result %s", id)
			}
			id = slug
		}
		tokens = append(tokens, fmt.Sprintf("%s\t%s\t%016x", kinds[i], id, math.Float64bits(ranks[i])))
	}
	slices.Sort(tokens)
	mode := "ordinary"
	if len(settings) != 0 {
		mode = "control"
		if strings.Contains(settings[0], "force_generic_plan") {
			mode = "generic"
		}
	}
	out := keywordProbeOutput(t, fmt.Sprintf("matches-%s-%d.txt", mode, run))
	if _, err := fmt.Fprintln(out, strings.Join(tokens, "\n")); err != nil {
		t.Fatal(err)
	}
	if err := out.Close(); err != nil {
		t.Fatal(err)
	}
	t.Logf("captured %d matching ranks for %s run %d", len(tokens), mode, run)
}
