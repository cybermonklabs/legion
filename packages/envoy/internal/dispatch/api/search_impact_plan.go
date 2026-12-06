package api

import (
	"fmt"
	"math"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// These are the runtime's own component builders, also available to an injected
// package-api diagnostic adapter. They never execute a corpus query. An adapter
// must label branch alternatives and sample bindings as components, not as a
// captured execution trace or one monolithic O5 statement.
const impactSnapshotSQL = `set transaction isolation level repeatable read, read only`

// Each statement O5 issues opens with one stable marker, so a statement log of an
// untimed request attributes every executed component, with its actual bound
// arguments, without a second interpretation of the SQL. Every marker ends in
// " */", so the full token never prefix-matches another marker.
const (
	impactMarkPrepare   = "/* seedspeed-impact:prepare */\n"
	impactMarkCount     = "/* seedspeed-impact:count */\n"
	impactMarkRarest    = "/* seedspeed-impact:rarest */\n"
	impactMarkGIN       = "/* seedspeed-impact:gin */\n"
	impactMarkAuthorGIN = "/* seedspeed-impact:author-gin */\n"
	impactMarkProjects  = "/* seedspeed-impact:projects */\n"
	impactMarkPosting   = "/* seedspeed-impact:posting */\n"
	impactMarkQueryBest = "/* seedspeed-impact:query-best */\n"
	impactMarkPage      = "/* seedspeed-impact:page */\n"
)

const impactPrepareSQL = impactMarkPrepare + `with q as (select case when $2 = '' then websearch_to_tsquery('english', $1)
	  when $3 = '' then websearch_to_tsquery('english', $2)
	  else websearch_to_tsquery('english', $2) && websearch_to_tsquery('english', $3) end as tsq)
	  select tsq::text, public.o5_lexemes(tsq) from q`

const impactAuthorSource = `(select si.* from search_items si where si.project_key is null or exists(
	  select from graph_nodes g where g.kind = si.node_kind and g.id = si.node_id and g.visibility = 'author')) s`

const impactBatchSource = `(select si.* from search_items si
	  where si.kind = $10 and si.id = any($11::text[])
	    and not exists(select from graph_nodes g where g.kind = si.node_kind
	      and g.id = si.node_id and g.visibility = 'author')) s`

// Separate equality and lower-score seeks retain an indexed cursor even for a
// common score with millions of tied items under a generic plan.
const impactPostingsSQL = impactMarkPosting + `select item,impact from (
		  (select item,impact from public.o5_impact_postings
		    where lexeme=$1 and project_key=$2 and kind=$3 and impact=$4 and item>$5
		    order by item limit 128)
		  union all
		  (select item,impact from public.o5_impact_postings
		    where lexeme=$1 and project_key=$2 and kind=$3 and impact<$4
		    order by impact desc,item limit 128)
		  ) remaining order by impact desc,item limit 128`

func impactPrepareArguments(p searchParameters) []any {
	return []any{p.text, strings.Join(p.broaden, " or "), p.excluded}
}

// impactReadForQuery is pure. The tsquery text and words normally come from the
// scalar impactPrepareSQL, which reads no corpus relation. Diagnostic adapters
// can execute just that scalar without executing a common-word search first.
func impactReadForQuery(p searchParameters, tsq string, words []string) impactRead {
	read := impactRead{parameters: p, tsq: tsq, words: words}
	projectType := "text"
	if p.projectScope() == searchSeveralProjects {
		projectType = "text[]"
	}
	// Bind all types even for a component that does not need every predicate.
	read.prefix = `with q as (select $1::tsquery as tsq, $2::` + projectType + ` as project_filter,
	  $3::text[] as own_keys, $4::text as status_filter, $5::text as author_filter,
	  $6::timestamptz as updated_since, $7::timestamptz as updated_to,
	  $8::jsonb as seen, $9::jsonb as sees), `
	keys := p.ownKeys
	if keys == nil {
		keys = []string{}
	}
	read.args = []any{tsq, p.projectArgument(), keys, p.status, p.author, p.since, p.until,
		refs.VisibilityArg(p.who), access.VisibilityArgument(p.viewer)}
	return read
}

func (r impactRead) countStatement() string {
	return impactMarkCount + r.kinds("search_items s", false) +
		`impact_counted as (select 1 from kinds limit 10001) select count(*) from impact_counted`
}

func (r impactRead) rarestStatement() string {
	return impactMarkRarest + r.q() + `select count(*) from (
		  select 1 from search_items s where s.search @@
		    ('''' || replace(replace($10::text, '\', '\\'), '''', '''''') || '''')::tsquery
		    and ` + r.parameters.projectScope().of("s.project_key") + `
		    and not (` + impactExcludedKinds(r.parameters.kinds) + `) limit 5001) hits`
}

func (r impactRead) projectsStatement() string {
	return impactMarkProjects + r.q() + `select p.key from projects p
	  where ` + r.parameters.projectScope().of("p.key") + ` and ` + access.ProjectClause("p.key", "$9") + ` order by p.key`
}

func (r impactRead) bestArguments(extra ...any) []any {
	args := append(append([]any(nil), r.args...), extra...)
	// The final issue key arm supplies named keys independently of candidates.
	args[2] = []string{}
	return args
}

func (l *impactList) postingArguments(project, kind string) []any {
	frontier := l.last.score
	if !l.started {
		frontier = math.Inf(1)
	}
	return []any{l.word, project, kind, frontier, l.last.id}
}

// impactPageStatement is the exact final fusion/placement/page component, not
// O2's cached statement. Selection contains the preceding O5 stages' output.
// A diagnostic sample must say where its candidate and count bindings came from.
func impactPageStatement(p searchParameters, selection impactSelection, vector []float32, identity string, scope meaningProjectScope) (string, []any) {
	args := searchQueryArguments(p)
	base, seen, excluded := 9, searchSeenParam, searchExcludedParam
	window := searchSince
	if p.until != nil {
		window = searchUntil
		seen++
	}
	if vector != nil {
		args = searchMeaningQueryArguments(p, vector, identity)
		base, seen, excluded = 12, searchMeaningSeenParam, searchMeaningExcludedParam
		if p.until != nil {
			seen++
		}
	}
	first := len(args) + 1
	kinds, ids, scores := impactCandidateArrays(selection.candidates)
	args = append(args, kinds, ids, scores, selection.total)
	// The candidates already passed the search's project scope, so its predicate keeps
	// every one of them; it stays, as O2's search_matches has it, because it is what binds
	// $2's type in a statement whose kinds leave out both issue arms, the one other place
	// that reads $2 (SQLSTATE 42P18 otherwise).
	matches := fmt.Sprintf(`with search_matches as materialized (
	  select distinct on (c.kind,c.id) c.kind, c.id, si.written_at, c.r from unnest($%d::text[], $%d::text[], $%d::float8[]) c(kind,id,r)
	  join search_items si on si.kind = c.kind and si.id = c.id
	  where %s
	)`, first, first+1, first+2, p.projectScope().of("si.project_key"))
	legs := buildSearchKeywordLegsFrom(searchImpactRank, p.projectScope(), window, p.kinds.candidateKinds(), matches)
	placement := p.kinds.placement(p.projectScope(), window)
	opener := searchQOpenerIn(base, window)
	matched := searchParam(first+3) + "::bigint"
	if vector == nil {
		return impactMarkPage + opener + searchKeywordList(legs, p.kinds.exclusion(), seen) + searchRankFusedSQL +
			placement.sql("legs", excluded, seen) + impactPlacedTotals(matched) + searchPlacedPageAndTail(seen), args
	}
	// Count meaning-only matches once, including overlap below keyword depth.
	matched = `least(10001::bigint, ` + matched + ` + (select count(*) from (
		  select distinct k.kind,k.id from kinds k,q where k.list = 'meaning'
		  and not (k.kind = 'issue' and k.id = any(q.own_keys))
		  and not exists(select from search_items si where si.kind = k.kind and si.id = k.id and si.search @@ q.tsq)) extra))`
	return impactMarkPage + opener + searchMeaningArms(scope, window, seen, p.kinds.candidateKinds()) +
		searchMeaningList(legs, p.kinds.exclusion(), seen, p.kinds.candidateKinds()) + searchRankFusedSQL + searchMeaningUnique +
		placement.sql("legs_unique", excluded, seen) + impactPlacedTotals(matched) + searchPlacedPageAndTail(seen), args
}
