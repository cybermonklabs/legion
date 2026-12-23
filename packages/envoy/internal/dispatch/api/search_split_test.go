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

// This file is the split of search's buffer reads:
// for a rare, a medium and a common word, in the every-project and the one-project form, on
// main's side (the statements frozen in search_oracle_test.go) and on the head's, how many shared
// buffers the keyword statement and the meaning statement read in each part of the plan - the
// keyword arms' ranking, the keyword arms' reads of their matches, each meaning arm, and the page.
//
// The head's side is the weighted statements built from searchQueryBody and
// searchQueryMeaningBody over the keyword legs of each kind's own search column
// (searchKeywordLegsSQL), each arm ranked by ts_rank_cd: the bodies a search at a cut
// (searchAsOfQuery, searchAsOfMeaningQuery) and the related-item check (relatedKeywordQuery,
// relatedMeaningBoundStatement) run over legs of their own. A search of the present does not run them: it
// ranks its keyword half by BM25 in a read of its own before its statement (readBM25), which has
// no ranking in its keyword arms for this split to measure.
//
// One pipeline serves the seeded database and production alike, since the production read login
// is reached through a command and not by a URL (packages/envoy/scripts/README.md, "The split of
// search's buffer reads"):
//
//  1. TestSearchReadSplitScript, gated on DISPATCH_SEARCH_SPLIT_OUT, writes subjects.sql there:
//     benchtime.Subjects' rules for the project, its issue's vector and model and the three
//     words, as one psql script, and whether the embeddings project_key fill is done. Beside it,
//     it writes subjects-read.sql, the production form of the same read (below, and
//     search_split_production_test.go).
//  2. psql runs subjects.sql, or the production form subjects-read.sql, against the database
//     measured and writes subjects.json.
//  3. TestSearchReadSplitScript, run again, reads subjects.json, prepares each statement once on
//     a migrated database of its own to learn its parameter types, and writes split.sql (one psql
//     script that explains every run), split.json (what each plan file it names is) and the
//     production form split-read/ (one file for each explain, and list.tsv).
//  4. psql runs split.sql against the database measured, which writes one JSON plan per run
//     under plans/. Or, on production, each file of split-read/ is one run of the read login's
//     command, which writes the plan file list.tsv names for it.
//  5. TestSearchReadSplitReport, gated on DISPATCH_SEARCH_SPLIT_IN, reads that directory, prints
//     every part's medians, spreads and match counts, and applies D8's rule. It also prints the
//     joined meaning statement's plans (searchSplitJoinedFile), which no rule judges.
//
// The production form, and the report of the joined statement's plans beside the split, are
// search_split_production_test.go's.
//
// The parser (searchSplitPlanOf, searchSplitOf) is written from the plans captured on a seeded
// database under testdata/search_split, and TestTheSearchSplitFindsEveryArmOfACapturedPlan and
// TestTheRankingIsTheKeywordArmsLessTheRankFreeArms read those fixtures in CI. The plans showed
// two shapes D8 did not name: in the meaning statements the keyword arms are a union nested in the
// arms' Append, and in the keyword statement Postgres pushes the visibility test over kinds into
// each arm. So an arm is its own select's subtree, below any such wrapper, and the visibility test
// stays in the page, where D8 puts it (searchSplitPlan.parts).

const (
	// searchSplitOutEnv names the directory TestSearchReadSplitScript writes subjects.sql,
	// split.sql and split.json to, and reads subjects.json from. CI leaves it unset.
	searchSplitOutEnv = "DISPATCH_SEARCH_SPLIT_OUT"
	// searchSplitInEnv names the directory TestSearchReadSplitReport reads: the one the script
	// was written to, after psql wrote the plans under it. CI leaves it unset.
	searchSplitInEnv = "DISPATCH_SEARCH_SPLIT_IN"
	// searchSplitRunsEnv is how many runs of each statement a side takes: 5 on the seeded database
	// when unset, and 3 on production, which the production run sets.
	searchSplitRunsEnv = "DISPATCH_SEARCH_SPLIT_RUNS"
	// searchSplitDefaultRuns is the seeded database's number of runs a side.
	searchSplitDefaultRuns = 5
	// searchSplitPassOverEnv is the words subjects-read.sql passes over, a comma list written into
	// it as a text array: the production form's pass_over (searchSplitSubjectsQuery). Unset or
	// empty passes over none.
	searchSplitPassOverEnv = "DISPATCH_SEARCH_SPLIT_PASS_OVER"
	// searchSplitReadDir is the production form's directory under the split's: one file for each
	// explain, and list.tsv (writeSearchSplitRead).
	searchSplitReadDir = "split-read"
)

// searchSplitSubjects are subjects.json: what subjects.sql reads of the database measured.
type searchSplitSubjects struct {
	// Project is the project holding the most issues, which the one-project form binds as $2.
	Project string `json:"project"`
	// Issue is that project's most heavily linked issue, whose stored vector and model are
	// QueryVector and Model, the meaning statement's $9 and $11 for every word.
	Issue       string `json:"issue"`
	Model       string `json:"model"`
	QueryVector string `json:"query_vector"`
	// Rare, Medium and Common are the three words, from Project's search_term_stats.
	Rare   string `json:"rare"`
	Medium string `json:"medium"`
	Common string `json:"common"`
	// Filled is embeddings_project_key_backfill's done, which decides the one-project form's
	// meaning statement (meaningStatementFor).
	Filled bool `json:"filled"`
}

// searchSplitSubjectsQuery is the one statement subjects.sql and subjects-read.sql read,
// benchtime.Subjects' rules (benchtime/subjects.go) for the subjects the split reads, printing one
// JSON object: the project holding the most issues; its issue with the most children and blockers
// together; that issue's stored vector and model; the rarest word of the project in at least 100
// of its items, the rarest in at least 1,000 and the commonest; and whether the embeddings
// project_key fill is done. Every tie is broken as benchtime breaks it. Each name of the database
// is written with its schema, as the production read login's rules ask.
//
// A word the rules choose that a public repository may not name (the plan's D8, "Production
// words in a public repository") is passed over for the next word by the same rule: passOver is
// a text array of such words, empty when none. subjects.sql reads it from psql's variable
// (searchSplitSubjectsSQL), and subjects-read.sql writes the words in (searchSplitSubjectsRead).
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

// searchSplitSubjectsSQL is subjects.sql, the seeded form: searchSplitSubjectsQuery as one psql
// script whose pass_over variable is psql's, empty when unset.
var searchSplitSubjectsSQL = `-- The subjects of search's split (TestSearchReadSplitScript, search_split_test.go), by the
-- rules of benchtime.Subjects. Run as:
--   psql "$URL" -X -q -At -v ON_ERROR_STOP=1 [-v pass_over='{word,...}'] -f subjects.sql -o subjects.json
\if :{?pass_over}
\else
\set pass_over '{}'
\endif
` + searchSplitSubjectsQuery(`:'pass_over'::text[]`)

// words is the three words in the order the script measures them, each by the name the report
// gives it.
func (s searchSplitSubjects) words() []searchSplitWord {
	return []searchSplitWord{{"rare", s.Rare}, {"medium", s.Medium}, {"common", s.Common}}
}

// searchSplitWord is one of the three words: its class and the lexeme the rules chose.
type searchSplitWord struct{ class, lexeme string }

// forms is the two forms of a request: every project ($2 empty) and the subject's project, each
// with the slug its plan files carry.
func (s searchSplitSubjects) forms() []searchSplitForm {
	return []searchSplitForm{{"every project", "every", ""}, s.oneProject()}
}

// oneProject is the subject's project as a form, the one the joined statement runs in.
func (s searchSplitSubjects) oneProject() searchSplitForm {
	return searchSplitForm{"one project", "project", s.Project}
}

// searchSplitForm is one form: its name, its slug in a plan file's name, and the project it binds.
type searchSplitForm struct{ name, slug, project string }

// searchSplitManifest is split.json: the subjects, the runs a side took, the settings every run
// was explained under, each plan file psql writes, and the joined meaning statement's plans that
// the report prints beside the split.
type searchSplitManifest struct {
	Subjects searchSplitSubjects     `json:"subjects"`
	Runs     int                     `json:"runs"`
	Settings []string                `json:"settings"`
	Plans    []searchSplitPlanFile   `json:"plans"`
	Joined   []searchSplitJoinedFile `json:"joined"`
}

// searchSplitPlanFile is one plan file of the manifest: the word, form, statement and side it is a run
// of, the shape of that statement (keyword, meaning-every, meaning-scoped or meaning-joined,
// search's own names, meaningStatementFor), whether it is the rank-free run, and which run it is.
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

// searchSplitPlanKind is one kind of explain of the split's directory: name is what split.json
// calls a plan of the joined statement of that kind (searchSplitJoinedFile's Plan), part is what
// list.tsv calls the file that explains it, and options are the explain's own.
type searchSplitPlanKind struct{ name, part, options string }

// searchSplitAnalyzed is the explain of every run that measures, the split's and a custom plan of
// the joined statement.
const searchSplitAnalyzed = "analyze, buffers, verbose, format json"

// The kinds of explain, in one table. A run of the split, which D8's rule judges, is a custom plan
// run with ANALYZE under force_custom_plan, which split.json's joined calls custom where the split
// runs the joined statement. The joined statement's plans beside the split, which no rule judges
// (searchSplitJoinedFile): a custom plan, run with the values written in; the same plan explained
// without ANALYZE, which reads no buffer and runs nothing, so it is the custom plan's shape even
// where the login's 30 s bound cut every run of it; and the generic plan, the text explained with
// its parameters. A run of the split that the login's 30 s bound cuts twice stops the production
// run (packages/envoy/scripts/README.md); a joined run cut twice is recorded as cut beside its
// plan file, and the run goes on.
var (
	searchSplitPlanSplit   = searchSplitPlanKind{"custom", "split", searchSplitAnalyzed}
	searchSplitPlanCustom  = searchSplitPlanKind{"custom", "joined-custom", searchSplitAnalyzed}
	searchSplitPlanPlain   = searchSplitPlanKind{"plain", "joined-plain", "verbose, format json"}
	searchSplitPlanGeneric = searchSplitPlanKind{"generic", "joined-generic", "generic_plan, verbose, format json"}
)

// searchSplitExplain is one run of the split's directory: an explain of the split, or of a plan of
// the joined statement beside it. TestSearchReadSplitScript lists every one in order, and renders
// split.sql (the runs of the split), split.json (their plan files, and the joined statement's) and
// split-read/ (every run) from that one list.
type searchSplitExplain struct {
	kind searchSplitPlanKind
	// file is the plan file it writes, relative to the split's directory.
	file string
	// word is the word it binds, none for a generic plan; side is main's or the head's; and run is
	// which run of its side it is, 0 for a plain or a generic plan.
	word searchSplitWord
	side string
	run  int
	// form, statement, shape and rankFree are a run of the split's (searchSplitPlanFile), empty
	// for a plan beside the split.
	form, statement, shape string
	rankFree               bool
	// name is the statement as split.sql prepares it, or the joined statement by the name it would
	// be prepared under, and sql is its text.
	name, sql string
	// settings are what it runs under. literals are its values as split.sql writes them into an
	// EXECUTE and values as the production form writes them in (searchSplitValues), none for a
	// generic plan.
	settings, literals, values []string
}

// planFile is split.json's entry of a run of the split.
func (e searchSplitExplain) planFile() searchSplitPlanFile {
	return searchSplitPlanFile{File: e.file, Word: e.word.class, Lexeme: e.word.lexeme, Form: e.form,
		Statement: e.statement, Shape: e.shape, Side: e.side, RankFree: e.rankFree, Run: e.run}
}

// inJoined reports whether split.json's joined lists it: every plan of the joined statement beside
// the split, and the split's own run of the joined statement, rank-free run apart.
func (e searchSplitExplain) inJoined() bool {
	return e.kind != searchSplitPlanSplit || e.shape == searchShapeMeaningJoined && !e.rankFree
}

// joinedFile is split.json's entry of a plan of the joined statement: the split's own run of it, or
// a plan beside the split (Extra).
func (e searchSplitExplain) joinedFile() searchSplitJoinedFile {
	return searchSplitJoinedFile{File: e.file, Plan: e.kind.name, Side: e.side, Word: e.word.class,
		Lexeme: e.word.lexeme, Run: e.run, Extra: e.kind != searchSplitPlanSplit}
}

// The two sides of the split, in the order each run explains them, and the two statements.
const (
	searchSplitMain    = "main"
	searchSplitHead    = "head"
	searchSplitKeyword = "keyword"
	searchSplitMeaning = "meaning"
)

// searchSplitSides are the two sides in that order.
var searchSplitSides = []string{searchSplitMain, searchSplitHead}

// searchColumnKeywordLegs is the oracle of the keyword legs over each kind's own search column,
// which no statement of the server runs: a search of the present and the related-item check read
// search_items (searchBM25Legs, relatedKeywordLegs), and a search at a cut reads each item's
// version at the cut (searchAsOfKeywordLegs). It is the five-kind union - issue, document,
// comment, ask, message - each matched against q.tsq and ranked by rank of its own table's search
// column, document_search's for a document, in the keyword arms' column shape
// (joinKeywordSearchArms). rank is ts_rank_cd (searchKeywordRank) or main's coordination rank of
// the related-item check (mainRelatedCoordinationRank). Each arm narrows its rows to the one
// project $2 names, or keeps every project's where $2 is empty, to the projects the caller may read now
// (searchProjectScope.ofReadable), and by q's three filters with a date window of its start alone
// (searchRowFilters).
//
// The issue arm is two disjoint arms, the issues q.tsq finds and the issues the query names by key
// (q.own_keys): the vector arm leaves out every issue the key arm answers, so the union is
// `union all` and no issue is listed twice.
func searchColumnKeywordLegs(rank func(searchColumn string) string) string {
	issue := `
  select 'issue' as kind, 'keyword' as list, i.key as issue_key, null::uuid as owner_artifact_id, null::uuid as artifact_id, i.key as id, null::text as block_id,
         null::text as window_id, null::text[] as covers,
         i.title as issue_title, i.status as issue_status,
         null::text as owner_project, null::text as owner_slug, null::text as owner_name, i.updated_at,
         false as own, ` + rank("i.search") + ` as r
    from issues i, q
   where i.search @@ q.tsq and not (i.key = any(q.own_keys)) and ` + searchOneProject.ofReadable("i.project_key") +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", searchSince) + `
  union all
  select 'issue', 'keyword', i.key, null::uuid, null::uuid, i.key, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         true, ` + rank("i.search") + `
    from q, unnest(q.own_keys) as named(key), issues i
   where i.key = named.key and ` + searchOneProject.ofReadable("i.project_key") +
		searchRowFilters("i.status", "i.created_by", "i.updated_at", searchSince)
	comment := `
  select 'comment' as kind, 'keyword', c.issue_key, c.artifact_id, coalesce(c.artifact_id, (c.anchor->>'artifact_id')::uuid), c.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, c.created_at),
         false, ` + rank("c.search") + `
    from comments c
    left join issues i on i.key = c.issue_key
    left join artifacts a on a.id = c.artifact_id
    left join projects p on p.key = a.project_key, q
   where c.search @@ q.tsq and ` + searchOneProject.ofOwnedReadable("coalesce(i.project_key, p.key)", "a.session_id") +
		searchRowFilters("i.status", "c.author", "coalesce(c.edited_at, c.created_at)", searchSince)
	ask := `
  select 'ask' as kind, 'keyword', k.issue_key, case when k.issue_key is null then coalesce(k.artifact_id, k.block_artifact_id) else null::uuid end,
         coalesce(k.artifact_id, k.block_artifact_id, ` + store.CastableUUID(`k.anchor->>'artifact_id'`) + `), k.id::text, ` + askBlockNodeSQL + `,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name, coalesce(i.updated_at, k.created_at),
         false, ` + rank("k.search") + `
    from asks k
    left join issues i on i.key = k.issue_key
    left join artifacts a on a.id = coalesce(k.artifact_id, k.block_artifact_id)
    left join projects p on p.key = a.project_key, q
   where k.search @@ q.tsq and ` + searchOneProject.ofOwnedReadable("coalesce(i.project_key, p.key)", "a.session_id") +
		searchRowFilters("i.status", "k.author", "coalesce(k.edited_at, k.created_at)", searchSince)
	message := `
  select 'message' as kind, 'keyword', m.issue_key, null::uuid, null::uuid, m.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, null::text, null::text, null::text, i.updated_at,
         false, ` + rank("m.search") + `
    from messages m join issues i on i.key = m.issue_key, q
   where m.search @@ q.tsq and ` + searchOneProject.ofReadable("i.project_key") +
		searchRowFilters("i.status", "m.author", "coalesce(m.edited_at, m.created_at)", searchSince)
	return strings.Join([]string{issue, "\n" + searchColumnDocumentKeywordLeg(rank), comment, ask, message}, "\n  union all")
}

// searchColumnDocumentKeywordLeg is searchColumnKeywordLegs' document arm alone, so that a
// measurement can rank and read it apart from the four arms beside it. It reads document_search
// (migration 20261101182447), one row per document holding its latest version's vector, and the
// join to artifacts decides the arm's project, kind and issue; an anti-join on
// artifact_deletions leaves out a document an earlier build's delete marked, whose
// document_search row stays. The text carries no newline of its own at either end: the legs join
// it to its neighbours with the union the arms are separated by, and a caller running the arm by
// itself wraps it in a select of its own.
func searchColumnDocumentKeywordLeg(rank func(searchColumn string) string) string {
	return `  select 'document' as kind, 'keyword', a.issue_key, case when a.issue_key is null then a.id else null::uuid end, a.id, a.id::text, null::text,
         null::text, null::text[],
         i.title, i.status, p.key, a.slug, a.name,
         coalesce(i.updated_at, v.created_at),
         false, ` + rank("v.search") + `
    from document_search v
    join artifacts a on a.id = v.artifact_id
    left join issues i on i.key = a.issue_key
    join projects p on p.key = a.project_key, q
   where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null) and v.search @@ q.tsq and ` + searchOneProject.ofReadable("p.key") +
		searchRowFilters("i.status", "a.created_by", "v.created_at", searchSince)
}

// searchKeywordLegsSQL is the oracle's keyword legs (searchColumnKeywordLegs), each arm ranked by
// ts_rank_cd with length normalisation (searchKeywordRank): the legs of the weighted statements
// this split and the package's other tests build.
var searchKeywordLegsSQL = searchColumnKeywordLegs(searchKeywordRank)

// searchSplitSQL is one statement as the split runs it: its text, and the same statement built
// with keyword legs that rank nothing, whose keyword arms read the same matches and no vector for
// a rank (D8, "The ranking").
type searchSplitSQL struct{ ranked, rankFree string }

// searchSplitRankFreeLegs is the oracle's keyword legs with the constant rank `0::real` in place of
// ts_rank_cd (searchColumnKeywordLegs takes the rank expression).
var searchSplitRankFreeLegs = searchColumnKeywordLegs(func(string) string { return "0::real" })

// The document arm's where clause as main wrote it and as the head writes it: the head's arm
// leaves out a document its delete marked (an anti-join on artifact_deletions).
const (
	searchSplitMainDocumentWhere = "where a.kind = 'doc' and v.search @@ q.tsq"
	searchSplitHeadDocumentWhere = "where a.kind = 'doc' and not exists (select 1 from artifact_deletions ad where ad.artifact_id = a.id and ad.deleted_at is not null) and v.search @@ q.tsq"
)

// searchSplitHeadClauses are the clauses by which the head's keyword legs differ from main's
// frozen legs, each as main wrote it and as the head writes it, with the number of arms that
// carry it: the document arm's where clause, and each arm's project scope (searchProjectScope.of),
// beside which the head tests whether the caller may read the row's project - ofReadable in the
// two issue arms, the document arm and the message arm, and ofOwnedReadable in the comment and
// ask arms, whose rows can belong to no project. Those tests read q.viewer, which main's
// statements do not bind.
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

// searchSplitHeadLegsOfMain is legs, main's, with each of the head's clauses
// (searchSplitHeadClauses) in place of main's, which holds legs to carrying each of main's
// clauses in exactly as many arms as the table names.
func searchSplitHeadLegsOfMain(t *testing.T, legs string) string {
	t.Helper()
	for _, clause := range searchSplitHeadClauses {
		legs = searchSplitSwapClause(t, "main's keyword legs", legs, clause.main, clause.head, clause.arms)
	}
	return legs
}

// searchSplitMainLegsOfHead is legs, the head's, with each of main's clauses
// (searchSplitHeadClauses) back in place of the head's: searchSplitHeadLegsOfMain undone, which
// holds legs to carrying each of the head's clauses in exactly as many arms as the table names.
func searchSplitMainLegsOfHead(t *testing.T, legs string) string {
	t.Helper()
	for _, clause := range searchSplitHeadClauses {
		legs = searchSplitSwapClause(t, "the head's rank-free legs", legs, clause.head, clause.main, clause.arms)
	}
	return legs
}

// searchSplitSwapClause is legs with by in place of every clause, which holds legs to carrying
// clause exactly arms times; whose names legs in the failure.
func searchSplitSwapClause(t *testing.T, whose, legs, clause, by string, arms int) string {
	t.Helper()
	if count := strings.Count(legs, clause); count != arms {
		t.Fatalf("%s hold the clause %q %d times; want %d", whose, clause, count, arms)
	}
	return strings.ReplaceAll(legs, clause, by)
}

// searchSplitStatements is every statement the split can run, by side and then by shape. The
// head's are the weighted statements built from searchQueryBody and searchQueryMeaningBody (the top
// of this file says what runs them), and its rank-free statements are built from the same builders
// over the rank-free legs. Main's are main's frozen texts with their keyword legs replaced by those
// same rank-free legs with main's clauses back in place of the head's (searchSplitMainLegsOfHead),
// which are main's own legs built rank-free, binding no q.viewer, once the head's ranked legs are
// main's but for those clauses: that is held first, against main's frozen legs
// (mainAt4975SearchKeywordLegs, search_oracle_test.go) with the head's clauses in place of main's
// (searchSplitHeadLegsOfMain), byte for byte, so any other change of the head's legs fails here
// instead of measuring main with the head's text.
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
		return searchQOpener(12, true) + searchQueryMeaningBody(legs, searchFusedSQL, "", searchMeaningSeenParam, scope, meaningVectorParams{first: searchMeaningSeenParam + 4})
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

// searchSplitPrepared is the name a statement is prepared under in split.sql.
func searchSplitPrepared(side, shape string, rankFree bool) string {
	name := side + "_" + strings.ReplaceAll(shape, "-", "_")
	if rankFree {
		name += "_rank_free"
	}
	return name
}

// searchSplitBound is what a statement of a word and form binds on side: its literals as split.sql
// writes them into an EXECUTE, and its values as the production form writes them in
// (searchSplitValues). The meaning statement binds the query vector, the floor and the model beside
// the keyword statement's arguments. Main's side binds main's own (mainAt4975Arguments), the
// broadened run's two empty values among them.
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

// searchSplitRuns lists the split's runs in the order split.sql explains them: for each word, form
// and statement (the weighted keyword statement, and the meaning statement meaningStatementFor
// picks for that form with subjects.json's filled), runs runs a side, alternating main's side and
// the head's, each side's run followed by its rank-free run, each side bound to its own arguments
// (searchSplitBound).
func searchSplitRuns(t *testing.T, subjects searchSplitSubjects, runs int, settings []string,
	statements map[string]map[string]searchSplitSQL) []searchSplitExplain {
	t.Helper()
	var list []searchSplitExplain
	for _, word := range subjects.words() {
		for _, form := range subjects.forms() {
			_, meaningShape := meaningStatementFor(&searchKinds(0).statements().searchMeaningForms, form.project, subjects.Filled, false)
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

// searchSplitScript is split.sql: it prepares each statement of list's runs of the split once, with
// the parameter types types names for it, and explains each of those runs in order, in a read-only
// transaction that is rolled back, under the run's settings, and writes the plan to the run's file
// under out. A plan beside the split (searchSplitJoinedFile) is no run of it.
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

// requireBenchtimeSubjects fails the script when subjects.json names other subjects than
// benchtime.Subjects reads from the same seeded database: subjects.sql is that test's rules as a
// psql script, so the two differing is the script reading other rows than the rules choose.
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

// searchSplitLiteral is value as split.sql writes it into an EXECUTE, the literal Postgres reads
// into the prepared statement's parameter of that place: each kind of value search binds
// (searchQueryArguments, searchMeaningQueryArguments). The query vector is psql's query_vector
// variable, set once at the top of the script, rather than its 1,536 numbers in every run.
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
		// Project visibility is JSON bytes. EXECUTE infers jsonb from the statement's
		// parameter, so quote the JSON as text rather than as PostgreSQL bytea.
		return store.QuoteLiteral(string(v))
	case int:
		return strconv.Itoa(v)
	case int64:
		// The capped count's answer, which a statement of the present binds after the bm25 read's
		// (searchBM25StatementArguments).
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

// searchSplitVectorVariable is the query vector as split.sql writes it, psql's variable.
const searchSplitVectorVariable = ":'query_vector'"

// writeSearchSplitFile writes one file of the split's directory.
func writeSearchSplitFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// searchSplitKinds are the five kinds search ranks, in the order its arms union them.
var searchSplitKinds = []string{"issue", "document", "comment", "ask", "message"}

// searchSplitBlocks is a count of shared buffers: those hit in the cache and those read into it.
// A part's buffer reads are the two summed (reads), since how they split depends on what the
// cache held, and both are printed.
type searchSplitBlocks struct{ hit, read float64 }

// searchSplitBlocksOf is node's shared buffers, its whole subtree's.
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

// searchSplitPassedThrough are the nodes a path from the arms' Append down to an arm passes
// through: an arm's own select shows its two literals at the top of its subtree, below the
// Subquery Scan that runs it as a subquery, the Unique and Sort of a `select distinct on` arm,
// and the Result that projects a union nested in the union.
var searchSplitPassedThrough = []string{"Subquery Scan", "Unique", "Sort", "Result"}

// searchSplitTextLiteral is one text literal as a VERBOSE plan prints it in an Output list,
// `'issue'::text`. A node projecting the column a literal fills prints it in parentheses,
// `('issue'::text)`, which is no arm of its own and is not matched.
var searchSplitTextLiteral = regexp.MustCompile(`^'((?:[^']|'')*)'::text$`)

// searchSplitLiterals is the kind and the list an arm's Output begins with, ok when it begins with
// two text literals.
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

// searchSplitArm is one arm of a statement: the kind and the list its select writes as its first
// two columns, and the node that select's subtree begins at.
type searchSplitArm struct {
	kind, list string
	node       int
}

// searchSplitPlan is one plan as the split reads it: every node (explaintest.Nodes) with each
// node's children, the arms' Append and its arms, the nodes between them, and the node CTE q's
// plan begins at.
type searchSplitPlan struct {
	nodes    []explaintest.Node
	children [][]int
	union    int
	arms     []searchSplitArm
	wrappers []int
	q        int
}

// searchSplitPlanOf reads raw, one `explain (analyze, buffers, verbose, format json)` answer of a
// search statement, and finds its arms by the rule the captured plans show (testdata/search_split).
//
// The arms' Append is found by its children and never by where it sits: it is the one Append each
// of whose children reaches an arm, down through Subquery Scan, Unique, Sort and Result nodes
// (each by its one child that begins no subplan) and into the children of an Append nested in it.
// An arm is the first node on that path whose Output begins with two text literals, a kind and a
// list. In the keyword statement the Append is under the plan named `CTE legs`, and each child is
// a Subquery Scan whose own child is the arm: Postgres pushes searchKindsCTE's visibility test into
// each arm, as that Subquery Scan's filter. In the meaning statements it is under `CTE kinds`,
// below the Subquery Scan that tests visibility over kinds; the keyword legs are a union nested in
// it, a Result over an Append of the six keyword arms; the meaning issue arm prints its literals
// at its Subquery Scan, the meaning document arm at its Unique, and the other three meaning arms
// one node below a Subquery Scan.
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

// armsOf is the arms reached from union's children and the nodes passed on the way, ok false when
// some child reaches no arm.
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

// ownChildren is node's children that begin no subplan: the rows it reads, rather than an init
// plan or a subplan its expressions run.
func (p searchSplitPlan) ownChildren(node int) []int {
	var own []int
	for _, child := range p.children[node] {
		if p.nodes[child].SubplanName == "" {
			own = append(own, child)
		}
	}
	return own
}

// under reports whether node is somewhere below ancestor.
func (p searchSplitPlan) under(node, ancestor int) bool {
	for parent := p.nodes[node].Parent; parent >= 0; parent = p.nodes[parent].Parent {
		if parent == ancestor {
			return true
		}
	}
	return false
}

// requireArms fails a plan whose arms are not the statement's: the five kinds' keyword arms with
// the issue kind twice (its matches, then the issues the query names by key), and in a meaning
// statement the five kinds' meaning arms besides.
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

// searchSplitPlanParts is one plan's split: the statement's total, the keyword arms' blocks, each
// meaning arm's and their sum, the page, and CTE q's.
type searchSplitPlanParts struct {
	total, keyword, meaningSum, page, q searchSplitBlocks
	meaning                             map[string]searchSplitBlocks
}

// parts splits the plan's blocks (the root's, every block the statement read once). Each arm is
// its select's subtree. CTE q is printed alone: where its plan read anything, the CTE Scan that ran
// it holds the same blocks again (explaintest's Node), and they are taken out of the arm that scan
// is in. The page is what is left, the total less the arms and CTE q: the ranking window, the
// fusion, the visibility test over kinds and the page's own reads.
//
// The page being what is left, the parts sum to the total by construction, so what holds them to
// it is that no block is in two parts or in none: the page holds no negative count, and what the
// arms' Append holds beyond its arms is exactly what the subplans hanging from the nodes between
// it and its arms read. Those are the visibility test the planner pushed into each keyword arm of
// the keyword statement (searchSplitPlanOf), which belongs to the page: a SubPlan over
// graph_nodes, and below it the InitPlan over artifacts its index condition reads, which runs
// when that SubPlan's scan is restarted, outside the scan's own count, so its blocks are added
// beside the SubPlan's (keyword.json). Every node beginning a subplan in those subtrees is
// therefore counted; a plan whose subplans nest otherwise fails here and is a new shape, to be
// captured as a fixture of its own.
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

// keywordTypes is the node types of each keyword arm's subtree, one string an arm, in the order
// the plan unions them.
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

// searchSplitMatch is one keyword arm's matches: the rows its select answered, its top node's
// actual rows times loops, before the visibility test.
type searchSplitMatch struct {
	arm, kind string
	rows      float64
}

// keywordMatches is each keyword arm's matches, in the order the plan unions them. The second
// issue arm is the issues the query names by key (searchColumnKeywordLegs).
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

// armReads reports whether the subtree of the plan's arm of list and kind reads relation.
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

// searchSplitParts is one run's split (D8, "The parts" and "The ranking"): the ranked run's parts,
// with its keyword arms split into the ranking, their blocks less the rank-free run's, and the
// reads of their matches, the rank-free run's keyword arms.
type searchSplitParts struct {
	searchSplitPlanParts
	ranking, matchReads searchSplitBlocks
}

// searchSplitOf splits one run of a statement, from its plan and the plan of the same run of the
// statement built with rank-free keyword legs. The two runs' keyword arms must have the same node
// types in the same order: otherwise the rank-free run read its matches another way, and the
// difference is not the ranking's.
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

// searchSplitRule is what D8's rule holds a part's head median to: nothing (a part printed
// alone), within main's spread of main's median, or below main's median.
type searchSplitRule int

const (
	searchSplitPrinted searchSplitRule = iota
	searchSplitWithin
	searchSplitBelow
)

// searchSplitPart is one part of a run's split, by the name the report gives it, and its rule.
type searchSplitPart struct {
	name string
	of   func(searchSplitParts) searchSplitBlocks
	rule searchSplitRule
}

// searchSplitPartsOf is a statement's parts, which sum to its total: the keyword arms' ranking and
// match reads, each meaning arm, the page and CTE q. The meaning document arm passes below main's
// median; every other part but CTE q passes within main's spread of it (D8, "The rule").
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

// searchSplitMiddle is the median and the spread (the largest less the smallest) of values, an odd
// number of runs.
func searchSplitMiddle(values []float64) (median, spread float64) {
	sorted := slices.Sorted(slices.Values(values))
	return sorted[len(sorted)/2], sorted[len(sorted)-1] - sorted[0]
}

// searchSplitSide is one side's runs of one statement for one word and form: the shape it ran,
// each run's split, and its first run's keyword matches.
type searchSplitSide struct {
	shape   string
	runs    []searchSplitParts
	matches []searchSplitMatch
}

// searchSplitKey names one plan file of a split's directory.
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

// reportSearchSplit prints and judges one word, form and statement (TestSearchReadSplitReport),
// and answers the head's side, ok false when a plan of it could not be split.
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

// searchSplitFixtures are the captured plans (testdata/search_split, its README.md says how each
// was captured): the medium word's plan of each of the head's statements, the keyword statement
// built with rank-free legs, and main's three meaning statements, whose document arm reads
// artifact_versions.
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

// readSearchSplitFixture reads one captured plan and finds its arms.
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
