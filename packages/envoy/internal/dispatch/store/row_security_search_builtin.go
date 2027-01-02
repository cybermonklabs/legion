//go:build testhooks

package store

import "fmt"

const builtinCandidatesHeader = `-- Where keyword search ranks with PostgreSQL's built-in text search, a request reads its candidates here. The function
-- holds the whole access rule of search_items, which is closed to requests, and gives no text and no word of an item.
`

const builtinCandidatesArguments = "text, text, tsquery, text[], text[], text, text, timestamptz, timestamptz, jsonb"

// BuiltinSearchWords is the common table expression that holds each word of $1, a question's words, as a query of its
// own. BuiltinSearchScore reads it.
const BuiltinSearchWords = `builtin_words as materialized (
  select array_agg(('''' || replace(replace(word, '\', '\\'), '''', '''''') || '''')::tsquery) as each
    from unnest(tsvector_to_array(to_tsvector('english', $1))) word)`

const builtinSearchAnyWord = `replace(plainto_tsquery('english', $1)::text, ' & ', ' | ')::tsquery`

// BuiltinSearchScore renders the two columns that order a vector in the built-in ranking, each the lower the better:
// how many of the words of $1 it holds, then PostgreSQL's own rank.
func BuiltinSearchScore(vector string) string {
	return `-(select count(*) from unnest((select each from builtin_words)) word where ` + vector + ` @@ word)::float8 as first,
            -ts_rank(` + vector + `, ` + builtinSearchAnyWord + `)::float8 as second`
}

const searchVectorByteLimit = 1 << 20

const builtinNameFits = `(case
  when pg_column_size(w.search) + pg_column_size(w.name) - 3 * (length(w.search) + length(w.name)) < %[1]d then true
  else (select coalesce(sum(letters + case when run > 0 then mod(letters, 2) + 2 + 2 * places else 0 end), 0) < %[1]d
          from (select run, sum(octet_length(lexeme)) as letters, sum(places) as places
                  from (select lexeme, places, count(*) filter (where places > 0) over (order by lexeme desc) as run
                          from (select lexeme, least(256, count(distinct least(16383, place)) filter (where place is not null)) as places
                                  from (select lexeme collate "C" as lexeme, place::int as place
                                          from unnest(w.name) left join lateral unnest(positions) p(place) on true
                                        union all
                                        select lexeme collate "C", place::int + (select coalesce(max(p.place), 0) from unnest(w.name), unnest(positions) p(place))
                                          from unnest(w.search) left join lateral unnest(positions) p(place) on true) placed
                                 group by lexeme) merged) entries
                 group by run) runs)
  end)`

// RowSecuritySearchBuiltinSQL renders the owner-run function that finds and scores a search's candidates in the
// built-in ranking. Its rows are those of the generator that the BM25 candidates come from
// (dispatch_search_items_statement), so both rankings hold one access rule.
func RowSecuritySearchBuiltinSQL() string {
	return builtinCandidatesHeader + fmt.Sprintf(`create function public.dispatch_search_builtin_candidates(
  words text, name_words text, condition tsquery, projects text[], kinds text[], status text, author_filter text,
  since timestamptz, until timestamptz, credential jsonb)
returns table (kind text, id text, written_at timestamptz, first double precision, second double precision, titled boolean)
language plpgsql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  return query execute $matched$with %[1]s
  select s.kind, s.id, s.written_at, scored.first, scored.second, scored.titled
    from ($matched$ || public.dispatch_search_items_statement('condition', '', false, false) || $matched$) s
   cross join lateral (
     select %[2]s,
            numnode(plainto_tsquery('english', $13)) > 0 and v.name @@ plainto_tsquery('english', $13) as titled
       from (select w.name, case when s.kind = 'document' and %[3]s
                                 then setweight(w.name, 'A') || w.search else w.search end as search
               from (select setweight(s.search, 'D', '{}'::text[]) as search, to_tsvector('english', s.name) as name offset 0) w
             offset 0) v
     offset 0) scored
   where numnode(plainto_tsquery('english', $1)) > 0$matched$
    using words, condition, coalesce(projects, '{}'), coalesce(kinds, '{}'), coalesce(status, ''), coalesce(author_filter, ''),
      since, until, null::tid[], null::text[], credential, null::integer, name_words;
end
$$;
revoke all on function public.dispatch_search_builtin_candidates(%[4]s) from public;
grant execute on function public.dispatch_search_builtin_candidates(%[4]s) to dispatch_app;
`, BuiltinSearchWords, BuiltinSearchScore("v.search"), fmt.Sprintf(builtinNameFits, searchVectorByteLimit), builtinCandidatesArguments)
}

// RowSecuritySearchBuiltinDownSQL drops what RowSecuritySearchBuiltinSQL creates.
func RowSecuritySearchBuiltinDownSQL() string {
	return "drop function public.dispatch_search_builtin_candidates(" + builtinCandidatesArguments + ");\n"
}
