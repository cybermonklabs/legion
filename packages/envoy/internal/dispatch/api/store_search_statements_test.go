package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestTheStoreHoldsEachSearchStatementAsItsRulesBuildIt holds each statement of the search table
// that the store writes out whole (store's search_items_reads.go) to the text the builders of the
// rules it binds make of it now: the access package's rules of the projects a reader may read,
// refs' rule of the nodes a reader may see, and this package's searchItemAccess and
// searchTermQueueProjectSQL. The store cannot call those builders, since their packages import
// it, so a change of a rule fails this test, which names the statement and the text to write in
// its place, until the store's statement is written again from it.
func TestTheStoreHoldsEachSearchStatementAsItsRulesBuildIt(t *testing.T) {
	t.Parallel()
	for _, statement := range []struct{ name, held, built string }{
		{"store.RelatedTermStatsCTEs", store.RelatedTermStatsCTEs, builtSearchItemsTermStats("own_items", "$6")},
		{"store.TextTermStatsQuery", store.TextTermStatsQuery, `
with text_lexemes as (
  select u.lexeme, coalesce(array_length(u.positions, 1), 1) as tf
    from unnest(search_vector('', search_document_text($2::text))) u
),
` + builtSearchItemsTermStats("", "$3") + `
select l.lexeme, l.tf, quote_literal(l.lexeme), s.df, ''::text, s.items
  from text_lexemes l
  join term_stats s on s.lexeme = l.lexeme`},
		{"store.ReadableOffersQuery", store.ReadableOffersQuery, `
	select offered.place
	  from unnest($1::text[], $2::text[]) with ordinality as offered (kind, id, place)
	 where ` + refs.VisibleEnd(`case offered.kind when 'document' then 'artifact' else offered.kind end`, `offered.id`, false, "$3") + `
	   and ` + searchItemAccess("offered.kind", "offered.id", "null::text", "null::text", "$4")},
		{"store.SearchTermQueuedProjectsQuery", store.SearchTermQueuedProjectsQuery, `select distinct p.project_key
  from (select ` + searchTermQueueProjectSQL + ` as project_key from search_term_queue q) p
 where p.project_key is not null
 order by 1`},
	} {
		if statement.held != statement.built {
			t.Errorf("%s is not the statement its rules build now; write it again as:\n%s", statement.name, statement.built)
		}
	}
}

// builtSearchItemsTermStats is the read of the search table's term statistics as the access
// package's rule of a reader's projects builds it (store.RelatedTermStatsCTEs): its CTEs for the
// reader whose projects the statement binds at sees, subtracting the counted items of the CTE
// subtracted names too, or of none where it is empty.
func builtSearchItemsTermStats(subtracted, sees string) string {
	counted := `select h.kind, h.id, h.lexemes from hidden h`
	if subtracted != "" {
		counted += ` union select x.kind, x.id, x.lexemes from ` + subtracted + ` x`
	}
	return `hidden as (
  select c.kind, c.id, c.lexemes
    from public.graph_nodes g
    left join public.artifacts a on g.kind = 'artifact' and a.ref_key = g.id
    join public.search_items_counted c
      on c.kind = case when g.kind = 'artifact' then 'document' else g.kind end
     and c.id = case when g.kind = 'artifact' then a.id::text else g.id end
   where g.visibility = 'author' and c.project_key = $1 and ` + access.ProjectClause("c.project_key", sees) + `
),
subtracted_counts as (
  select u.lexeme, count(*) as n
    from (` + counted + `) x cross join lateral unnest(x.lexemes) u(lexeme)
   where u.lexeme in (select lexeme from text_lexemes)
   group by u.lexeme
),
totals as (
  select greatest(t.items - (select count(*) from hidden), 0) as items
    from public.search_items_term_totals t
   where t.project_key = $1 and ` + access.ProjectClause("t.project_key", sees) + `
),
term_stats as (
  select l.lexeme,
         case when t.items is not null and s.ndoc is not null then greatest(s.ndoc - coalesce(x.n, 0), 0) end as df,
         t.items
    from text_lexemes l
    left join totals t on true
    left join public.search_items_terms s on s.project_key = $1 and s.lexeme = l.lexeme and ` + access.ProjectClause("s.project_key", sees) + `
    left join subtracted_counts x on x.lexeme = l.lexeme
)`
}
