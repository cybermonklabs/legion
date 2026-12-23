package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"text/tabwriter"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/benchtime"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
)

const (
	searchSplitOutEnv      = "DISPATCH_SEARCH_SPLIT_OUT"
	searchSplitInEnv       = "DISPATCH_SEARCH_SPLIT_IN"
	searchSplitRunsEnv     = "DISPATCH_SEARCH_SPLIT_RUNS"
	searchSplitDefaultRuns = 5
	searchSplitPassOverEnv = "DISPATCH_SEARCH_SPLIT_PASS_OVER"
	searchSplitReadDir     = "split-read"
)

type searchSplitSubjects struct {
	Project     string `json:"project"`
	Issue       string `json:"issue"`
	Model       string `json:"model"`
	QueryVector string `json:"query_vector"`
	Rare        string `json:"rare"`
	Medium      string `json:"medium"`
	Common      string `json:"common"`
	Filled      bool   `json:"filled"`
}

func searchSplitSubjectsQuery(passOver string) string {
	return `with project as (
  select i.project_key as key from public.issues i group by i.project_key order by count(*) desc, i.project_key limit 1
), issue as (
  select i.key from public.issues i, project p
   where i.project_key = p.key
   order by (select count(*) from public.issues c where c.parent_key = i.key)
          + (select count(*) from public.issue_links l where l.issue_key = i.key) desc, i.key
   limit 1
), vector as (
  select e.embedding::text as query_vector, e.model from public.embeddings e, issue
   where e.kind = 'issue' and e.id = issue.key and e.embedding is not null and e.model is not null
), words as (
  select s.lexeme, s.ndoc from public.search_term_stats s, project p
   where s.project_key = p.key and s.lexeme <> all (` + passOver + `)
)
select json_build_object(
  'project', (select key from project),
  'issue', (select key from issue),
  'model', (select model from vector),
  'query_vector', (select query_vector from vector),
  'rare', (select lexeme from words where ndoc >= 100 order by ndoc, lexeme limit 1),
  'medium', (select lexeme from words where ndoc >= 1000 order by ndoc, lexeme limit 1),
  'common', (select lexeme from words order by ndoc desc, lexeme limit 1),
  'filled', (select done from public.embeddings_project_key_backfill));
`
}

var searchSplitSubjectsSQL = `-- The subjects of search's split (TestSearchReadSplitScript, search_split_test.go), by the
-- rules of benchtime.Subjects. Run as:
--   psql "$URL" -X -q -At -v ON_ERROR_STOP=1 [-v pass_over='{word,...}'] -f subjects.sql -o subjects.json
\if :{?pass_over}
\else
\set pass_over '{}'
\endif
` + searchSplitSubjectsQuery(`:'pass_over'::text[]`)

func (s searchSplitSubjects) words() []searchSplitWord {
	return []searchSplitWord{{"rare", s.Rare}, {"medium", s.Medium}, {"common", s.Common}}
}

type searchSplitWord struct{ class, lexeme string }

func (s searchSplitSubjects) forms() []searchSplitForm {
	return []searchSplitForm{{"every project", "every", ""}, s.oneProject()}
}

func (s searchSplitSubjects) oneProject() searchSplitForm {
	return searchSplitForm{"one project", "project", s.Project}
}

type searchSplitForm struct{ name, slug, project string }

type searchSplitManifest struct {
	Subjects searchSplitSubjects     `json:"subjects"`
	Runs     int                     `json:"runs"`
	Settings []string                `json:"settings"`
	Plans    []searchSplitPlanFile   `json:"plans"`
	Joined   []searchSplitJoinedFile `json:"joined"`
}

type searchSplitPlanFile struct {
	File      string `json:"file"`
	Word      string `json:"word"`
	Lexeme    string `json:"lexeme"`
	Form      string `json:"form"`
	Statement string `json:"statement"`
	Shape     string `json:"shape"`
	Side      string `json:"side"`
	RankFree  bool   `json:"rank_free"`
	Run       int    `json:"run"`
}

type searchSplitPlanKind struct{ name, part, options string }

const searchSplitAnalyzed = "analyze, buffers, verbose, format json"

var (
	searchSplitPlanSplit   = searchSplitPlanKind{"custom", "split", searchSplitAnalyzed}
	searchSplitPlanCustom  = searchSplitPlanKind{"custom", "joined-custom", searchSplitAnalyzed}
	searchSplitPlanPlain   = searchSplitPlanKind{"plain", "joined-plain", "verbose, format json"}
	searchSplitPlanGeneric = searchSplitPlanKind{"generic", "joined-generic", "generic_plan, verbose, format json"}
)

type searchSplitExplain struct {
	kind                       searchSplitPlanKind
	file                       string
	word                       searchSplitWord
	side                       string
	run                        int
	form, statement, shape     string
	rankFree                   bool
	name, sql                  string
	settings, literals, values []string
}

func (e searchSplitExplain) planFile() searchSplitPlanFile {
	return searchSplitPlanFile{File: e.file, Word: e.word.class, Lexeme: e.word.lexeme, Form: e.form,
		Statement: e.statement, Shape: e.shape, Side: e.side, RankFree: e.rankFree, Run: e.run}
}

func (e searchSplitExplain) inJoined() bool {
	return e.kind != searchSplitPlanSplit || e.shape == searchShapeMeaningJoined && !e.rankFree
}

func (e searchSplitExplain) joinedFile() searchSplitJoinedFile {
	return searchSplitJoinedFile{File: e.file, Plan: e.kind.name, Side: e.side, Word: e.word.class,
		Lexeme: e.word.lexeme, Run: e.run, Extra: e.kind != searchSplitPlanSplit}
}

const (
	searchSplitMain    = "main"
	searchSplitHead    = "head"
	searchSplitKeyword = "keyword"
	searchSplitMeaning = "meaning"
)

var searchSplitSides = []string{searchSplitMain, searchSplitHead}

var searchKeywordLegsSQL = searchKeywordLegs(searchKeywordRank)

type searchSplitSQL struct{ ranked, rankFree string }

var searchSplitRankFreeLegs = searchKeywordLegs(func(string) string { return "0::real" })

const (
	searchSplitMainDocumentWhere = "where a.kind = 'doc' and v.search @@ q.tsq"
	searchSplitHeadDocumentWhere = "where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null) and v.search @@ q.tsq"
)

var searchSplitHeadClauses = []struct {
	main, head string
	arms       int
}{
	{searchSplitMainDocumentWhere, searchSplitHeadDocumentWhere, 1},
	{searchOneProject.of("i.project_key"), searchOneProject.ofReadable("i.project_key"), 3},
	{searchOneProject.of("p.key"), searchOneProject.ofReadable("p.key"), 1},
	{searchOneProject.of("coalesce(i.project_key, p.key)"),
		searchOneProject.ofOwnedReadable("coalesce(i.project_key, p.key)", "a.session_id"), 2},
}

func searchSplitHeadLegsOfMain(t *testing.T, legs string) string {
	t.Helper()
	for _, clause := range searchSplitHeadClauses {
		legs = searchSplitSwapClause(t, "main's keyword legs", legs, clause.main, clause.head, clause.arms)
	}
	return legs
}

func searchSplitMainLegsOfHead(t *testing.T, legs string) string {
	t.Helper()
	for _, clause := range searchSplitHeadClauses {
		legs = searchSplitSwapClause(t, "the head's rank-free legs", legs, clause.head, clause.main, clause.arms)
	}
	return legs
}

func searchSplitSwapClause(t *testing.T, whose, legs, clause, by string, arms int) string {
	t.Helper()
	if count := strings.Count(legs, clause); count != arms {
		t.Fatalf("%s hold the clause %q %d times; want %d", whose, clause, count, arms)
	}
	return strings.ReplaceAll(legs, clause, by)
}

func searchSplitStatements(t *testing.T) map[string]map[string]searchSplitSQL {
	t.Helper()
	if headOfMain := searchSplitHeadLegsOfMain(t, mainAt4975SearchKeywordLegs); searchKeywordLegsSQL != headOfMain {
		at := 0
		for at < min(len(searchKeywordLegsSQL), len(headOfMain)) && searchKeywordLegsSQL[at] == headOfMain[at] {
			at++
		}
		excerpt := func(legs string) string { return legs[max(0, at-40):min(len(legs), at+80)] }
		t.Fatalf("the head's keyword legs (searchKeywordLegsSQL) are not main's frozen legs (mainAt4975SearchKeywordLegs) with the head's clauses (searchSplitHeadClauses), so they are not main's own legs: they first differ at byte %d, the head's legs reading %q there and main's %q",
			at, excerpt(searchKeywordLegsSQL), excerpt(headOfMain))
	}
	mainRankFreeLegs := searchSplitMainLegsOfHead(t, searchSplitRankFreeLegs)
	mainRankFree := func(statement string) string {
		if count := strings.Count(statement, mainAt4975SearchKeywordLegs); count != 1 {
			t.Fatalf("main's statement holds its keyword legs %d times; want once", count)
		}
		return strings.Replace(statement, mainAt4975SearchKeywordLegs, mainRankFreeLegs, 1)
	}
	headMeaning := func(legs string, scope meaningProjectScope) string {
		return searchQOpener(12, true) + searchQueryMeaningBody(legs, searchFusedSQL, "", searchMeaningSeenParam, scope)
	}
	headKeyword := func(legs string) string {
		return searchQOpener(9, false) + searchQueryBody(legs, searchFusedSQL, "", searchSeenParam)
	}
	return map[string]map[string]searchSplitSQL{
		searchSplitMain: {
			searchShapeKeyword:       {mainAt4975SearchQuery, mainRankFree(mainAt4975SearchQuery)},
			searchShapeMeaningEvery:  {mainAt4975SearchQueryMeaning, mainRankFree(mainAt4975SearchQueryMeaning)},
			searchShapeMeaningScoped: {mainAt4975SearchQueryMeaningScoped, mainRankFree(mainAt4975SearchQueryMeaningScoped)},
			searchShapeMeaningJoined: {mainAt4975SearchQueryMeaningJoined, mainRankFree(mainAt4975SearchQueryMeaningJoined)},
		},
		searchSplitHead: {
			searchShapeKeyword: {headKeyword(searchKeywordLegsSQL), headKeyword(searchSplitRankFreeLegs)},
			searchShapeMeaningEvery: {headMeaning(searchKeywordLegsSQL, meaningEveryProject),
				headMeaning(searchSplitRankFreeLegs, meaningEveryProject)},
			searchShapeMeaningScoped: {headMeaning(searchKeywordLegsSQL, meaningOneProject),
				headMeaning(searchSplitRankFreeLegs, meaningOneProject)},
			searchShapeMeaningJoined: {headMeaning(searchKeywordLegsSQL, meaningOneProjectJoined),
				headMeaning(searchSplitRankFreeLegs, meaningOneProjectJoined)},
		},
	}
}

// TestTheSplitHoldsTheHeadsKeywordLegsToMains runs searchSplitStatements' hold of the head's
// keyword legs to main's frozen legs, which allows the head's clauses alone
// (searchSplitHeadClauses): the deleted-document clause, and the test of the caller's access to
// the row's project beside each arm's project scope. It needs no database and no script
// directory, so a change of the legs is caught in every run and not only where the split's
// scripts are written (TestSearchReadSplitScript).
func TestTheSplitHoldsTheHeadsKeywordLegsToMains(t *testing.T) {
	t.Parallel()
	searchSplitStatements(t)
}

func searchSplitPrepared(side, shape string, rankFree bool) string {
	name := side + "_" + strings.ReplaceAll(shape, "-", "_")
	if rankFree {
		name += "_rank_free"
	}
	return name
}

func searchSplitBound(t *testing.T, subjects searchSplitSubjects, word searchSplitWord, form searchSplitForm,
	statement, side string) (literals, values []string) {
	t.Helper()
	arguments := searchQueryArguments(t.Context(), searchParameters{text: word.lexeme, project: form.project, limit: searchDefaultLimit, viewer: everyProjectViewer})
	if statement == searchSplitMeaning {
		arguments = slices.Concat(arguments[:8], []any{subjects.QueryVector, searchMeaningFloor, subjects.Model}, arguments[8:])
	}
	if side == searchSplitMain {
		arguments = mainAt4975Arguments(arguments, statement == searchSplitMeaning)
	}
	literals = make([]string, 0, len(arguments))
	for _, argument := range arguments {
		literals = append(literals, searchSplitLiteral(t, argument, subjects.QueryVector))
	}
	return literals, searchSplitValues(literals, subjects.QueryVector)
}

func searchSplitRuns(t *testing.T, subjects searchSplitSubjects, runs int, settings []string,
	statements map[string]map[string]searchSplitSQL) []searchSplitExplain {
	t.Helper()
	var list []searchSplitExplain
	for _, word := range subjects.words() {
		for _, form := range subjects.forms() {
			_, meaningShape := meaningStatementFor(searchKinds(0).statements(), form.project, subjects.Filled, false)
			for _, statement := range []struct{ name, shape string }{
				{searchSplitKeyword, searchShapeKeyword}, {searchSplitMeaning, meaningShape},
			} {
				bound := map[string][2][]string{}
				for _, side := range searchSplitSides {
					literals, values := searchSplitBound(t, subjects, word, form, statement.name, side)
					bound[side] = [2][]string{literals, values}
				}
				for run := 1; run <= runs; run++ {
					for _, side := range searchSplitSides {
						for _, rankFree := range []bool{false, true} {
							sql, fileSuffix := statements[side][statement.shape].ranked, ""
							if rankFree {
								sql, fileSuffix = statements[side][statement.shape].rankFree, "-rank-free"
							}
							list = append(list, searchSplitExplain{kind: searchSplitPlanSplit,
								file: filepath.Join("plans", fmt.Sprintf("%s-%s-%s-%s%s-%d.json",
									word.class, form.slug, statement.name, side, fileSuffix, run)),
								word: word, side: side, run: run, form: form.name, statement: statement.name,
								shape: statement.shape, rankFree: rankFree,
								name: searchSplitPrepared(side, statement.shape, rankFree), sql: sql,
								settings: settings, literals: bound[side][0], values: bound[side][1]})
						}
					}
				}
			}
		}
	}
	return list
}

func searchSplitScript(out string, runs int, subjects searchSplitSubjects, list []searchSplitExplain,
	types map[string][]string) string {
	var script strings.Builder
	fmt.Fprintf(&script, `-- split.sql: search's split (TestSearchReadSplitScript, search_split_test.go), %d runs a side.
-- Run as: psql "$URL" -X -q -v ON_ERROR_STOP=1 -f %s
-- Each plan is written to the file split.json names for it.
\set ON_ERROR_STOP on
\encoding UTF8
\pset format unaligned
\pset tuples_only on
\set query_vector '%s'

`, runs, filepath.Join(out, "split.sql"), subjects.QueryVector)
	prepared := map[string]string{}
	for _, run := range list {
		if run.kind == searchSplitPlanSplit {
			prepared[run.name] = run.sql
		}
	}
	for _, name := range slices.Sorted(maps.Keys(prepared)) {
		fmt.Fprintf(&script, "prepare %s (%s) as%s;\n\n", name, strings.Join(types[name], ", "), prepared[name])
	}
	for _, run := range list {
		if run.kind != searchSplitPlanSplit {
			continue
		}
		comment := ""
		if run.rankFree {
			comment = ", rank-free"
		}
		fmt.Fprintf(&script, "-- %s word, %s, %s statement (%s), %s's side%s, run %d of %d\nbegin transaction read only;\n",
			run.word.class, run.form, run.statement, run.shape, run.side, comment, run.run, runs)
		for _, setting := range run.settings {
			script.WriteString(setting + ";\n")
		}
		fmt.Fprintf(&script, "explain (%s) execute %s(%s) \\g '%s'\nrollback;\n\n",
			run.kind.options, run.name, strings.Join(run.literals, ", "), filepath.Join(out, run.file))
	}
	return script.String()
}

// TestSearchReadSplitScript writes the split's psql scripts into the directory
// DISPATCH_SEARCH_SPLIT_OUT names (steps 1 and 3 at the top of this file).
//
// subjects.sql and subjects-read.sql are written every time. Without a subjects.json beside them
// the test ends there, so its first run on a database writes the script psql then runs. With one,
// it lists every run (searchSplitExplain) once, and renders split.sql, split.json and split-read/
// from that list. split.sql prepares each statement once with the parameter types this test
// learned by preparing it on a migrated database of its own (storetest.Open), and then explains
// every run: for each word, form and statement (the keyword statement searchQuery, and the meaning
// statement meaningStatementFor picks for that form with subjects.json's filled),
// DISPATCH_SEARCH_SPLIT_RUNS runs a side (5 when unset), alternating main's side and the head's,
// each side's run followed by its rank-free run. Each run is `explain (analyze, buffers, verbose,
// format json) execute` of the prepared statement with its literals, in a read-only transaction
// that is rolled back, under `plan_cache_mode = force_custom_plan`, as production's first runs of a
// statement plan it, and searchMeaningScan's settings, not the bound beginSearchScan sets ahead of
// them (TestStatementTimings says why a measurement leaves it out). Each run carries no statement
// bound of its own. The seeded database bounds nothing. On production the read-only login holds
// every statement to 30 s and refuses a `SET` of `statement_timeout`. psql writes each plan under
// plans/ by the name split.json gives it.
//
// Beside split.sql it writes the production form, split-read/ (writeSearchSplitRead): the same
// runs in the same order, one file each, every file `set local search_path = public`, the same
// settings and `explain (analyze, buffers, verbose, format json)` of the statement with its values
// written in (searchSplitWrittenIn), and list.tsv, which names each file, the plan file it writes
// (the one split.sql writes for that run) and its part (searchSplitPlanKind). After the split's
// runs come the joined statement's plans (searchSplitJoinedFile, searchSplitJoinedRuns): where the
// one-project form runs another meaning statement, the same number of runs a side of the joined
// one, alternating; for each word and side its custom plan explained without ANALYZE; and for each
// side its generic plan, `explain (generic_plan, verbose, format json)` of the text with its
// parameters under searchMeaningScan's settings. split.sql runs none of them. Every text a file
// writes values into is prepared again on the migrated database, which must find no parameter
// left, and every generic plan is explained there, so that a text Postgres cannot type fails here
// rather than on production.
//
// On the seeded database, where DISPATCH_BENCH_DATABASE_URL names it too, the subjects are read
// with benchtime.Open as well, and subjects.json must name the same ones: that is what holds
// subjects.sql to benchtime's rules before it reads production.
func TestSearchReadSplitScript(t *testing.T) {
	t.Parallel()
	out := os.Getenv(searchSplitOutEnv)
	if out == "" {
		t.Skip(searchSplitOutEnv + " must name the directory the split's scripts are written to; CI leaves it unset")
	}
	out, err := filepath.Abs(out)
	if err != nil {
		t.Fatalf("resolve %s: %v", searchSplitOutEnv, err)
	}
	if err := os.MkdirAll(filepath.Join(out, "plans"), 0o755); err != nil {
		t.Fatalf("make the plans directory: %v", err)
	}
	writeSearchSplitFile(t, filepath.Join(out, "subjects.sql"), searchSplitSubjectsSQL)
	writeSearchSplitFile(t, filepath.Join(out, "subjects-read.sql"), searchSplitSubjectsRead(t, os.Getenv(searchSplitPassOverEnv)))
	raw, err := os.ReadFile(filepath.Join(out, "subjects.json"))
	if os.IsNotExist(err) {
		t.Logf("wrote %s; run it against the database measured, then this test again:\n  psql \"$URL\" -X -q -At -v ON_ERROR_STOP=1 -f %s -o %s",
			filepath.Join(out, "subjects.sql"), filepath.Join(out, "subjects.sql"), filepath.Join(out, "subjects.json"))
		t.Logf("or, through the read login's command, its production form %s, which passes over the words %s lists:\n  psql -X -q -w -v ON_ERROR_STOP=1 -A -t --single-transaction -c 'SET TRANSACTION READ ONLY' -f - \"$CONNINFO\" < %s > %s",
			filepath.Join(out, "subjects-read.sql"), searchSplitPassOverEnv, filepath.Join(out, "subjects-read.sql"), filepath.Join(out, "subjects.json"))
		return
	}
	if err != nil {
		t.Fatalf("read subjects.json: %v", err)
	}
	var subjects searchSplitSubjects
	if err := json.Unmarshal(raw, &subjects); err != nil {
		t.Fatalf("decode subjects.json: %v\n%s", err, raw)
	}
	for name, value := range map[string]string{
		"project": subjects.Project, "issue": subjects.Issue, "model": subjects.Model,
		"query_vector": subjects.QueryVector, "rare": subjects.Rare, "medium": subjects.Medium, "common": subjects.Common,
	} {
		if value == "" {
			t.Fatalf("subjects.json names no %s, so the database measured holds no such subject:\n%s", name, raw)
		}
	}
	if url := os.Getenv(benchtime.DatabaseURLEnv); url != "" {
		requireBenchtimeSubjects(t, benchtime.Open(t, url), subjects)
	}

	runs := searchSplitDefaultRuns
	if value := os.Getenv(searchSplitRunsEnv); value != "" {
		runs, err = strconv.Atoi(value)
		if err != nil || runs < 3 || runs%2 == 0 {
			t.Fatalf("%s=%q; want an odd number of runs, 3 or more, so each side has a middle run and a spread", searchSplitRunsEnv, value)
		}
	}
	settings := append([]string{"set local plan_cache_mode = force_custom_plan"}, searchMeaningScan...)

	statements := searchSplitStatements(t)
	list := slices.Concat(searchSplitRuns(t, subjects, runs, settings, statements),
		searchSplitJoinedRuns(t, subjects, runs, settings, statements))
	manifest := searchSplitManifest{Subjects: subjects, Runs: runs, Settings: settings}
	texts := map[string]string{}
	for _, run := range list {
		if run.kind == searchSplitPlanSplit {
			manifest.Plans = append(manifest.Plans, run.planFile())
		}
		if run.inJoined() {
			manifest.Joined = append(manifest.Joined, run.joinedFile())
		}
		texts[run.name] = run.sql
	}

	database := storetest.Open(t)
	ctx := context.Background()
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire a connection to prepare the statements on: %v", err)
	}
	defer connection.Release()
	types := map[string][]string{}
	for _, name := range slices.Sorted(maps.Keys(texts)) {
		types[name] = statementTypes(t, connection, texts[name])
	}
	writeSearchSplitFile(t, filepath.Join(out, "split.sql"), searchSplitScript(out, runs, subjects, list, types))
	encoded, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		t.Fatalf("encode split.json: %v", err)
	}
	writeSearchSplitFile(t, filepath.Join(out, "split.json"), string(encoded)+"\n")
	writeSearchSplitRead(t, connection, out, list, types)
	t.Logf("subjects: project=%s issue=%s model=%s words=%s/%s/%s filled=%t", subjects.Project, subjects.Issue,
		subjects.Model, subjects.Rare, subjects.Medium, subjects.Common, subjects.Filled)
	t.Logf("the acting credential ($%d of the keyword statement, $%d of the meaning statement) binds %s: refs.VisibilityArg of a reader who proves no author, as TestStatementTimings binds it",
		searchSeenParam, searchMeaningSeenParam,
		searchSplitLiteral(t, searchQueryArguments(t.Context(), searchParameters{})[searchSeenParam-1], subjects.QueryVector))
	t.Logf("wrote %s (%d plans); run it against the database measured:\n  psql \"$URL\" -X -q -v ON_ERROR_STOP=1 -f %s",
		filepath.Join(out, "split.sql"), len(manifest.Plans), filepath.Join(out, "split.sql"))
	t.Logf("or, on production, its production form %s: %d files, the split's %d runs and then %d plans of the joined statement beside the split, each file one run of the read login's command in the order %s names them (packages/envoy/scripts/README.md, \"The split of search's buffer reads\")",
		filepath.Join(out, searchSplitReadDir), len(list), len(manifest.Plans), len(list)-len(manifest.Plans),
		filepath.Join(out, searchSplitReadDir, "list.tsv"))
}

func requireBenchtimeSubjects(t *testing.T, runner *benchtime.Runner, subjects searchSplitSubjects) {
	t.Helper()
	bound := runner.Subjects()
	var filled bool
	if err := runner.Conn().QueryRow(context.Background(), embeddingProjectKeysFilledQuery).Scan(&filled); err != nil {
		t.Fatalf("read whether the embeddings project_key fill is done: %v", err)
	}
	for _, pair := range []struct{ what, script, rules string }{
		{"project", subjects.Project, bound.Project},
		{"issue", subjects.Issue, bound.Issue},
		{"model", subjects.Model, bound.EmbeddingModel},
		{"query vector", subjects.QueryVector, bound.QueryVector},
		{"rare word", subjects.Rare, bound.RareWord},
		{"medium word", subjects.Medium, bound.MediumWord},
		{"common word", subjects.Common, bound.CommonWord},
		{"filled", strconv.FormatBool(subjects.Filled), strconv.FormatBool(filled)},
	} {
		if pair.script != pair.rules {
			t.Errorf("subjects.json names the %s %.80q; benchtime's rules read %.80q", pair.what, pair.script, pair.rules)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
}

func searchSplitLiteral(t *testing.T, value any, vector string) string {
	t.Helper()
	switch v := value.(type) {
	case nil:
		return "null"
	case bool:
		return strconv.FormatBool(v)
	case string:
		if v == vector {
			return searchSplitVectorVariable
		}
		return store.QuoteLiteral(v)
	case []byte:
		return store.QuoteLiteral(string(v))
	case int:
		return strconv.Itoa(v)
	case int64:
		return strconv.FormatInt(v, 10)
	case float64:
		return strconv.FormatFloat(v, 'g', -1, 64)
	case []string:
		elements := make([]string, len(v))
		for index, element := range v {
			elements[index] = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(element) + `"`
		}
		return store.QuoteLiteral("{" + strings.Join(elements, ",") + "}")
	case []time.Time:
		elements := make([]string, len(v))
		for index, value := range v {
			elements[index] = value.Format(time.RFC3339Nano)
		}
		return searchSplitLiteral(t, elements, vector)
	case *time.Time:
		if v == nil {
			return "null"
		}
		return store.QuoteLiteral(v.Format(time.RFC3339Nano))
	}
	t.Fatalf("split.sql has no literal for a %T (%v)", value, value)
	return ""
}

const searchSplitVectorVariable = ":'query_vector'"

func writeSearchSplitFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

var searchSplitKinds = []string{"issue", "document", "comment", "ask", "message"}

type searchSplitBlocks struct{ hit, read float64 }

func searchSplitBlocksOf(node explaintest.Node) searchSplitBlocks {
	return searchSplitBlocks{node.SharedHitBlocks, node.SharedReadBlocks}
}

func (b searchSplitBlocks) plus(other searchSplitBlocks) searchSplitBlocks {
	return searchSplitBlocks{b.hit + other.hit, b.read + other.read}
}

func (b searchSplitBlocks) minus(other searchSplitBlocks) searchSplitBlocks {
	return searchSplitBlocks{b.hit - other.hit, b.read - other.read}
}

func (b searchSplitBlocks) reads() float64 { return b.hit + b.read }

func (b searchSplitBlocks) String() string {
	return fmt.Sprintf("%.0f (hit %.0f, read %.0f)", b.reads(), b.hit, b.read)
}

var searchSplitPassedThrough = []string{"Subquery Scan", "Unique", "Sort", "Result"}

var searchSplitTextLiteral = regexp.MustCompile(`^'((?:[^']|'')*)'::text$`)

func searchSplitLiterals(output []string) (kind, list string, ok bool) {
	if len(output) < 2 {
		return "", "", false
	}
	first, second := searchSplitTextLiteral.FindStringSubmatch(output[0]), searchSplitTextLiteral.FindStringSubmatch(output[1])
	if first == nil || second == nil {
		return "", "", false
	}
	return strings.ReplaceAll(first[1], "''", "'"), strings.ReplaceAll(second[1], "''", "'"), true
}

type searchSplitArm struct {
	kind, list string
	node       int
}

type searchSplitPlan struct {
	nodes    []explaintest.Node
	children [][]int
	union    int
	arms     []searchSplitArm
	wrappers []int
	q        int
}

func searchSplitPlanOf(t testing.TB, raw []byte) (searchSplitPlan, error) {
	t.Helper()
	nodes := explaintest.Nodes(t, explaintest.OnePlan(t, raw))
	plan := searchSplitPlan{nodes: nodes, children: explaintest.Children(nodes), union: -1, q: -1}
	for index, node := range nodes {
		if node.SubplanName == "CTE q" {
			if plan.q >= 0 {
				return plan, errors.New("the plan begins CTE q twice")
			}
			plan.q = index
		}
	}
	if plan.q < 0 {
		return plan, errors.New("the plan begins no CTE q, which every search statement opens with")
	}
	for index, node := range nodes {
		if node.Type != "Append" || (plan.union >= 0 && plan.under(index, plan.union)) {
			continue
		}
		arms, wrappers, ok := plan.armsOf(index)
		if !ok {
			continue
		}
		if plan.union >= 0 {
			return plan, fmt.Errorf("nodes %d and %d are both an Append each of whose children reaches an arm", plan.union, index)
		}
		plan.union, plan.arms, plan.wrappers = index, arms, wrappers
	}
	if plan.union < 0 {
		return plan, errors.New("no Append of the plan has an arm under each of its children")
	}
	return plan, nil
}

func (p searchSplitPlan) armsOf(union int) (arms []searchSplitArm, wrappers []int, ok bool) {
	children := p.ownChildren(union)
	if len(children) == 0 {
		return nil, nil, false
	}
	for _, child := range children {
		node := child
		for {
			if kind, list, found := searchSplitLiterals(p.nodes[node].Output); found {
				arms = append(arms, searchSplitArm{kind: kind, list: list, node: node})
				break
			}
			wrappers = append(wrappers, node)
			if p.nodes[node].Type == "Append" {
				nested, nestedWrappers, found := p.armsOf(node)
				if !found {
					return nil, nil, false
				}
				arms, wrappers = append(arms, nested...), append(wrappers, nestedWrappers...)
				break
			}
			own := p.ownChildren(node)
			if !slices.Contains(searchSplitPassedThrough, p.nodes[node].Type) || len(own) != 1 {
				return nil, nil, false
			}
			node = own[0]
		}
	}
	return arms, wrappers, true
}

func (p searchSplitPlan) ownChildren(node int) []int {
	var own []int
	for _, child := range p.children[node] {
		if p.nodes[child].SubplanName == "" {
			own = append(own, child)
		}
	}
	return own
}

func (p searchSplitPlan) under(node, ancestor int) bool {
	for parent := p.nodes[node].Parent; parent >= 0; parent = p.nodes[parent].Parent {
		if parent == ancestor {
			return true
		}
	}
	return false
}

func (p searchSplitPlan) requireArms(meaning bool) error {
	want := map[string]int{"keyword issue": 1}
	for _, kind := range searchSplitKinds {
		want["keyword "+kind]++
		if meaning {
			want["meaning "+kind]++
		}
	}
	got := map[string]int{}
	for _, arm := range p.arms {
		got[arm.list+" "+arm.kind]++
	}
	if !maps.Equal(got, want) {
		return fmt.Errorf("the plan's arms are %v; want %v", got, want)
	}
	return nil
}

type searchSplitPlanParts struct {
	total, keyword, meaningSum, page, q searchSplitBlocks
	meaning                             map[string]searchSplitBlocks
}

func (p searchSplitPlan) parts(meaning bool) (searchSplitPlanParts, error) {
	if err := p.requireArms(meaning); err != nil {
		return searchSplitPlanParts{}, err
	}
	q := searchSplitBlocksOf(p.nodes[p.q])
	ranQ := -1
	if q.reads() > 0 {
		for index, node := range p.nodes {
			if node.Type == "CTE Scan" && node.CTE == "q" && searchSplitBlocksOf(node) == q {
				if ranQ >= 0 {
					return searchSplitPlanParts{}, fmt.Errorf("CTE Scans %d and %d of q both hold the %s blocks CTE q read", ranQ, index, q)
				}
				ranQ = index
			}
		}
		if ranQ < 0 {
			return searchSplitPlanParts{}, fmt.Errorf("no CTE Scan of q holds the %s blocks CTE q read", q)
		}
	}
	parts := searchSplitPlanParts{total: searchSplitBlocksOf(p.nodes[0]), q: q, meaning: map[string]searchSplitBlocks{}}
	var armed, held searchSplitBlocks
	for _, arm := range p.arms {
		blocks := searchSplitBlocksOf(p.nodes[arm.node])
		armed = armed.plus(blocks)
		if ranQ >= 0 && p.under(ranQ, arm.node) {
			blocks = blocks.minus(q)
		}
		if arm.list == searchSplitKeyword {
			parts.keyword = parts.keyword.plus(blocks)
			continue
		}
		parts.meaning[arm.kind] = parts.meaning[arm.kind].plus(blocks)
		parts.meaningSum = parts.meaningSum.plus(blocks)
	}
	for _, wrapper := range p.wrappers {
		for _, child := range p.children[wrapper] {
			if p.nodes[child].SubplanName == "" {
				continue
			}
			for _, node := range explaintest.Subtree(p.nodes, child) {
				if p.nodes[node].SubplanName != "" {
					held = held.plus(searchSplitBlocksOf(p.nodes[node]))
				}
			}
		}
	}
	if beyond := searchSplitBlocksOf(p.nodes[p.union]).minus(armed); beyond != held {
		return searchSplitPlanParts{}, fmt.Errorf("the arms' Append holds %s beyond its arms, and the subplans between it and its arms read %s: some block under the Append is in no part", beyond, held)
	}
	parts.page = parts.total.minus(parts.keyword).minus(parts.meaningSum).minus(q)
	if parts.page.hit < 0 || parts.page.read < 0 {
		return searchSplitPlanParts{}, fmt.Errorf("the page reads %s: some block is counted in two parts", parts.page)
	}
	return parts, nil
}

func (p searchSplitPlan) keywordTypes() []string {
	var types []string
	for _, arm := range p.arms {
		if arm.list != searchSplitKeyword {
			continue
		}
		var arms []string
		for _, node := range explaintest.Subtree(p.nodes, arm.node) {
			arms = append(arms, p.nodes[node].Type)
		}
		types = append(types, strings.Join(arms, ", "))
	}
	return types
}

type searchSplitMatch struct {
	arm, kind string
	rows      float64
}

func (p searchSplitPlan) keywordMatches() []searchSplitMatch {
	var matches []searchSplitMatch
	issues := 0
	for _, arm := range p.arms {
		if arm.list != searchSplitKeyword {
			continue
		}
		name := arm.kind
		if arm.kind == "issue" {
			if issues++; issues == 2 {
				name = "issue named by key"
			}
		}
		node := p.nodes[arm.node]
		matches = append(matches, searchSplitMatch{arm: name, kind: arm.kind, rows: node.Rows * node.Loops})
	}
	return matches
}

func (p searchSplitPlan) armReads(list, kind, relation string) bool {
	for _, arm := range p.arms {
		if arm.list != list || arm.kind != kind {
			continue
		}
		for _, node := range explaintest.Subtree(p.nodes, arm.node) {
			if p.nodes[node].Relation == relation {
				return true
			}
		}
	}
	return false
}

type searchSplitParts struct {
	searchSplitPlanParts
	ranking, matchReads searchSplitBlocks
}

func searchSplitOf(ranked, rankFree searchSplitPlan, meaning bool) (searchSplitParts, error) {
	rankedParts, err := ranked.parts(meaning)
	if err != nil {
		return searchSplitParts{}, fmt.Errorf("the ranked run: %w", err)
	}
	freeParts, err := rankFree.parts(meaning)
	if err != nil {
		return searchSplitParts{}, fmt.Errorf("the rank-free run: %w", err)
	}
	if rankedTypes, freeTypes := ranked.keywordTypes(), rankFree.keywordTypes(); !slices.Equal(rankedTypes, freeTypes) {
		return searchSplitParts{}, fmt.Errorf("the ranked and the rank-free runs' keyword arms differ in their node types:\n  ranked:    %s\n  rank-free: %s",
			strings.Join(rankedTypes, "; "), strings.Join(freeTypes, "; "))
	}
	return searchSplitParts{
		searchSplitPlanParts: rankedParts,
		ranking:              rankedParts.keyword.minus(freeParts.keyword),
		matchReads:           freeParts.keyword,
	}, nil
}

type searchSplitRule int

const (
	searchSplitPrinted searchSplitRule = iota
	searchSplitWithin
	searchSplitBelow
)

type searchSplitPart struct {
	name string
	of   func(searchSplitParts) searchSplitBlocks
	rule searchSplitRule
}

func searchSplitPartsOf(meaning bool) []searchSplitPart {
	parts := []searchSplitPart{
		{"keyword ranking", func(s searchSplitParts) searchSplitBlocks { return s.ranking }, searchSplitWithin},
		{"keyword match reads", func(s searchSplitParts) searchSplitBlocks { return s.matchReads }, searchSplitWithin},
	}
	if meaning {
		for _, kind := range searchSplitKinds {
			rule := searchSplitWithin
			if kind == "document" {
				rule = searchSplitBelow
			}
			parts = append(parts, searchSplitPart{"meaning " + kind + " arm",
				func(s searchSplitParts) searchSplitBlocks { return s.meaning[kind] }, rule})
		}
	}
	return append(parts,
		searchSplitPart{"page", func(s searchSplitParts) searchSplitBlocks { return s.page }, searchSplitWithin},
		searchSplitPart{"CTE q", func(s searchSplitParts) searchSplitBlocks { return s.q }, searchSplitPrinted})
}

func searchSplitMiddle(values []float64) (median, spread float64) {
	sorted := slices.Sorted(slices.Values(values))
	return sorted[len(sorted)/2], sorted[len(sorted)-1] - sorted[0]
}

type searchSplitSide struct {
	shape   string
	runs    []searchSplitParts
	matches []searchSplitMatch
}

type searchSplitKey struct {
	word, form, statement, side string
	rankFree                    bool
	run                         int
}

// TestSearchReadSplitReport reads the directory DISPATCH_SEARCH_SPLIT_IN names, which
// TestSearchReadSplitScript wrote split.json to and psql the plans under (step 5 at the top of
// this file), and prints, for each word, form and statement, each run's split on each side, with
// every part's shared hit and read blocks and the parts summed against the run's total, then each
// part's median and spread on both sides with D8's rule: the meaning document arm passes when the
// head's median is below main's, and every other part but CTE q when the head's median is within
// main's spread of main's. For each word and form it prints the matches of each of the head's
// keyword arms, and the common word fails when it matches 1,000 or fewer items of every kind.
// split.sql and the production form write the same plan files, so it reads either alike. Last it
// prints the joined statement's plans beside the split (reportSearchSplitJoined), which it judges
// by no rule.
//
// Everything is printed before anything fails, so a failing report is still a whole report.
func TestSearchReadSplitReport(t *testing.T) {
	t.Parallel()
	in := os.Getenv(searchSplitInEnv)
	if in == "" {
		t.Skip(searchSplitInEnv + " must name a directory TestSearchReadSplitScript and psql filled; CI leaves it unset")
	}
	raw, err := os.ReadFile(filepath.Join(in, "split.json"))
	if err != nil {
		t.Fatalf("read split.json: %v", err)
	}
	var manifest searchSplitManifest
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatalf("decode split.json: %v", err)
	}
	files := map[searchSplitKey]searchSplitPlanFile{}
	for _, file := range manifest.Plans {
		files[searchSplitKey{file.Word, file.Form, file.Statement, file.Side, file.RankFree, file.Run}] = file
	}
	subjects := manifest.Subjects
	t.Logf("subjects: project=%s issue=%s model=%s words=%s/%s/%s filled=%t; %d runs a side; each run under: %s",
		subjects.Project, subjects.Issue, subjects.Model, subjects.Rare, subjects.Medium, subjects.Common,
		subjects.Filled, manifest.Runs, strings.Join(manifest.Settings, "; "))

	commonest, commonestKind := 0.0, ""
	for _, word := range subjects.words() {
		for _, form := range subjects.forms() {
			var keywordHead searchSplitSide
			for _, statement := range []string{searchSplitKeyword, searchSplitMeaning} {
				head, ok := reportSearchSplit(t, in, manifest.Runs, files, word, form, statement)
				if ok && statement == searchSplitKeyword {
					keywordHead = head
				}
			}
			if keywordHead.matches == nil {
				continue
			}
			byKind := map[string]float64{}
			var listed []string
			for _, match := range keywordHead.matches {
				byKind[match.kind] += match.rows
				listed = append(listed, fmt.Sprintf("%s %.0f", match.arm, match.rows))
			}
			t.Logf("%s word %q, %s: the head's keyword arms match %s", word.class, word.lexeme, form.name, strings.Join(listed, ", "))
			if word.class == "common" {
				for _, kind := range searchSplitKinds {
					if byKind[kind] > commonest {
						commonest, commonestKind = byKind[kind], kind
					}
				}
			}
		}
	}
	if commonest <= 1000 {
		t.Errorf("the common word %q matches at most %.0f items of one kind (%s); D8 asks for more than 1,000 items of a kind",
			subjects.Common, commonest, commonestKind)
	} else {
		t.Logf("the common word %q matches %.0f items of one kind (%s), more than 1,000", subjects.Common, commonest, commonestKind)
	}
	reportSearchSplitJoined(t, in, manifest)
}

func reportSearchSplit(t *testing.T, in string, runs int, files map[searchSplitKey]searchSplitPlanFile,
	word searchSplitWord, form searchSplitForm, statement string) (searchSplitSide, bool) {
	t.Helper()
	subject := fmt.Sprintf("%s word %q, %s, %s statement", word.class, word.lexeme, form.name, statement)
	sides := map[string]searchSplitSide{}
	for _, side := range searchSplitSides {
		var read searchSplitSide
		for run := 1; run <= runs; run++ {
			plans := map[bool]searchSplitPlan{}
			for _, rankFree := range []bool{false, true} {
				file, ok := files[searchSplitKey{word.class, form.name, statement, side, rankFree, run}]
				if !ok {
					t.Errorf("%s: split.json names no plan of %s's run %d (rank-free %t)", subject, side, run, rankFree)
					return searchSplitSide{}, false
				}
				raw, err := os.ReadFile(filepath.Join(in, file.File))
				if err != nil {
					t.Errorf("%s: read %s: %v", subject, file.File, err)
					return searchSplitSide{}, false
				}
				plan, err := searchSplitPlanOf(t, raw)
				if err != nil {
					t.Errorf("%s: %s: %v", subject, file.File, err)
					return searchSplitSide{}, false
				}
				plans[rankFree] = plan
				read.shape = file.Shape
			}
			split, err := searchSplitOf(plans[false], plans[true], statement == searchSplitMeaning)
			if err != nil {
				t.Errorf("%s: %s's run %d: %v", subject, side, run, err)
				return searchSplitSide{}, false
			}
			if run == 1 {
				read.matches = plans[false].keywordMatches()
			}
			read.runs = append(read.runs, split)
		}
		sides[side] = read
	}

	parts := searchSplitPartsOf(statement == searchSplitMeaning)
	var report strings.Builder
	fmt.Fprintf(&report, "%s (main's %s, the head's %s), shared buffer reads (hit plus read) of each part:\n",
		subject, sides[searchSplitMain].shape, sides[searchSplitHead].shape)
	for _, side := range searchSplitSides {
		for run, split := range sides[side].runs {
			var terms []string
			var sum searchSplitBlocks
			for _, part := range parts {
				terms = append(terms, part.name+" "+part.of(split).String())
				sum = sum.plus(part.of(split))
			}
			fmt.Fprintf(&report, "  %s run %d: %s = %s; total %s\n", side, run+1, strings.Join(terms, " + "), sum, split.total)
			if sum != split.total {
				t.Errorf("%s: %s's run %d: the parts sum to %s; the total is %s", subject, side, run+1, sum, split.total)
			}
		}
	}
	table := tabwriter.NewWriter(&report, 0, 0, 2, ' ', 0)
	fmt.Fprintln(table, "  part\tmain median\tmain spread\thead median\thead spread\trule")
	printed := append(slices.Clone(parts),
		searchSplitPart{"total", func(s searchSplitParts) searchSplitBlocks { return s.total }, searchSplitPrinted})
	if statement == searchSplitMeaning {
		printed = append(printed,
			searchSplitPart{"meaning arms summed", func(s searchSplitParts) searchSplitBlocks { return s.meaningSum }, searchSplitPrinted})
	}
	for _, part := range printed {
		medians, spreads := map[string]float64{}, map[string]float64{}
		for _, side := range searchSplitSides {
			var values []float64
			for _, split := range sides[side].runs {
				values = append(values, part.of(split).reads())
			}
			medians[side], spreads[side] = searchSplitMiddle(values)
		}
		before, after, spread := medians[searchSplitMain], medians[searchSplitHead], spreads[searchSplitMain]
		verdict := "printed"
		switch part.rule {
		case searchSplitWithin:
			verdict = fmt.Sprintf("within main's spread: |%.0f - %.0f| = %.0f <= %.0f", after, before, math.Abs(after-before), spread)
			if math.Abs(after-before) > spread {
				verdict = "FAILS " + verdict
				t.Errorf("%s: the head's %s median %.0f is %.0f from main's %.0f, beyond main's spread %.0f",
					subject, part.name, after, math.Abs(after-before), before, spread)
			} else {
				verdict = "passes " + verdict
			}
		case searchSplitBelow:
			verdict = fmt.Sprintf("below main's median: %.0f < %.0f", after, before)
			if after >= before {
				verdict = "FAILS " + verdict
				t.Errorf("%s: the head's %s median %.0f is not below main's %.0f", subject, part.name, after, before)
			} else {
				verdict = "passes " + verdict
			}
		}
		fmt.Fprintf(table, "  %s\t%.0f\t%.0f\t%.0f\t%.0f\t%s\n", part.name, before, spread, after, spreads[searchSplitHead], verdict)
	}
	if err := table.Flush(); err != nil {
		t.Fatalf("print the report: %v", err)
	}
	t.Log(report.String())
	return sides[searchSplitHead], true
}

var searchSplitFixtures = []struct {
	file          string
	meaning, main bool
}{
	{"keyword.json", false, false},
	{"keyword_rank_free.json", false, false},
	{"meaning_every.json", true, false},
	{"meaning_scoped.json", true, false},
	{"meaning_joined.json", true, false},
	{"main_meaning_every.json", true, true},
	{"main_meaning_scoped.json", true, true},
	{"main_meaning_joined.json", true, true},
}

func readSearchSplitFixture(t *testing.T, name string) searchSplitPlan {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "search_split", name))
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	plan, err := searchSplitPlanOf(t, raw)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return plan
}

// The split finds every arm of each captured plan, and its parts sum to the plan's total with no
// block in two parts or in none (searchSplitPlan.parts). Each meaning arm is the arm of its kind:
// main's meaning document arm reads artifact_versions for its date, and the head's reads none.
func TestTheSearchSplitFindsEveryArmOfACapturedPlan(t *testing.T) {
	t.Parallel()
	for _, fixture := range searchSplitFixtures {
		t.Run(fixture.file, func(t *testing.T) {
			t.Parallel()
			plan := readSearchSplitFixture(t, fixture.file)
			parts, err := plan.parts(fixture.meaning)
			if err != nil {
				t.Fatal(err)
			}
			if sum := parts.keyword.plus(parts.meaningSum).plus(parts.page).plus(parts.q); sum != parts.total {
				t.Errorf("keyword arms %s + meaning arms %s + page %s + CTE q %s = %s; the total is %s",
					parts.keyword, parts.meaningSum, parts.page, parts.q, sum, parts.total)
			}
			if parts.keyword.reads() == 0 {
				t.Errorf("the keyword arms read no block of the medium word's matches")
			}
			if !fixture.meaning {
				return
			}
			for _, kind := range searchSplitKinds {
				if parts.meaning[kind].reads() == 0 {
					t.Errorf("the meaning %s arm reads no block", kind)
				}
			}
			if reads := plan.armReads(searchSplitMeaning, "document", "artifact_versions"); reads != fixture.main {
				t.Errorf("the meaning document arm reads artifact_versions: %t; want %t", reads, fixture.main)
			}
		})
	}
}

// The ranking is the keyword arms' blocks less those of the same run of the statement built with
// rank-free legs, which reads the same matches with the same node types and no vector for a rank,
// and the reads of the matches are the rank-free run's keyword arms. The fixtures are that pair:
// each ranked keyword arm writes ts_rank_cd as its rank and each rank-free one the constant, and
// ts_rank_cd reads blocks the constant does not. A rank-free run whose keyword arms read their
// matches through another node fails the split.
func TestTheRankingIsTheKeywordArmsLessTheRankFreeArms(t *testing.T) {
	t.Parallel()
	ranked, rankFree := readSearchSplitFixture(t, "keyword.json"), readSearchSplitFixture(t, "keyword_rank_free.json")
	for _, pair := range []struct {
		run          string
		plan         searchSplitPlan
		rank, absent string
	}{{"ranked", ranked, "ts_rank_cd(", "'0'::real"}, {"rank-free", rankFree, "'0'::real", "ts_rank_cd("}} {
		for _, arm := range pair.plan.arms {
			output := strings.Join(pair.plan.nodes[arm.node].Output, ", ")
			if !strings.Contains(output, pair.rank) || strings.Contains(output, pair.absent) {
				t.Errorf("the %s run's keyword %s arm outputs %s; want its rank written %s", pair.run, arm.kind, output, pair.rank)
			}
		}
	}

	split, err := searchSplitOf(ranked, rankFree, false)
	if err != nil {
		t.Fatal(err)
	}
	rankedParts, err := ranked.parts(false)
	if err != nil {
		t.Fatal(err)
	}
	freeParts, err := rankFree.parts(false)
	if err != nil {
		t.Fatal(err)
	}
	if want := rankedParts.keyword.minus(freeParts.keyword); split.ranking != want {
		t.Errorf("the ranking is %s; want the ranked keyword arms' %s less the rank-free ones' %s, %s",
			split.ranking, rankedParts.keyword, freeParts.keyword, want)
	}
	if split.matchReads != freeParts.keyword {
		t.Errorf("the match reads are %s; want the rank-free keyword arms' %s", split.matchReads, freeParts.keyword)
	}
	if split.ranking.reads() <= 0 {
		t.Errorf("the ranking reads %s: ts_rank_cd read no block the constant rank did not", split.ranking)
	}
	if sum := split.ranking.plus(split.matchReads).plus(split.page).plus(split.q); sum != split.total {
		t.Errorf("ranking %s + match reads %s + page %s + CTE q %s = %s; the total is %s",
			split.ranking, split.matchReads, split.page, split.q, sum, split.total)
	}

	changed := rankFree
	changed.nodes = slices.Clone(rankFree.nodes)
	scan := slices.IndexFunc(explaintest.Subtree(changed.nodes, changed.arms[0].node), func(node int) bool {
		return changed.nodes[node].Type == "Bitmap Heap Scan"
	})
	if scan < 0 {
		t.Fatal("the rank-free run's first keyword arm reads its matches through no Bitmap Heap Scan")
	}
	changed.nodes[explaintest.Subtree(changed.nodes, changed.arms[0].node)[scan]].Type = "Seq Scan"
	if _, err := searchSplitOf(ranked, changed, false); err == nil {
		t.Error("a rank-free run whose first keyword arm reads its matches by a Seq Scan split without failing")
	}
}
