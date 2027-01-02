-- Where keyword search ranks with PostgreSQL's built-in text search, a request reads its candidates here. The function
-- holds the whole access rule of search_items, which is closed to requests, and gives no text and no word of an item.
create function public.dispatch_search_builtin_candidates(
  words text, name_words text, condition tsquery, projects text[], kinds text[], status text, author_filter text,
  since timestamptz, until timestamptz, credential jsonb)
returns table (kind text, id text, written_at timestamptz, first double precision, second double precision, titled boolean)
language plpgsql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  return query execute $matched$with builtin_words as materialized (
  select array_agg(('''' || replace(replace(word, '\', '\\'), '''', '''''') || '''')::tsquery) as each
    from unnest(tsvector_to_array(to_tsvector('english', $1))) word)
  select s.kind, s.id, s.written_at, scored.first, scored.second, scored.titled
    from ($matched$ || public.dispatch_search_items_statement('condition', '', false, false) || $matched$) s
   cross join lateral (
     select -(select count(*) from unnest((select each from builtin_words)) word where v.search @@ word)::float8 as first,
            -ts_rank(v.search, replace(plainto_tsquery('english', $1)::text, ' & ', ' | ')::tsquery)::float8 as second,
            numnode(plainto_tsquery('english', $13)) > 0 and v.name @@ plainto_tsquery('english', $13) as titled
       from (select w.name, case when s.kind = 'document' and (case
  when pg_column_size(w.search) + pg_column_size(w.name) - 3 * (length(w.search) + length(w.name)) < 1048576 then true
  else (select coalesce(sum(letters + case when run > 0 then mod(letters, 2) + 2 + 2 * places else 0 end), 0) < 1048576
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
  end)
                                 then setweight(w.name, 'A') || w.search else w.search end as search
               from (select setweight(s.search, 'D', '{}'::text[]) as search, to_tsvector('english', s.name) as name offset 0) w
             offset 0) v
     offset 0) scored
   where numnode(plainto_tsquery('english', $1)) > 0$matched$
    using words, condition, coalesce(projects, '{}'), coalesce(kinds, '{}'), coalesce(status, ''), coalesce(author_filter, ''),
      since, until, null::tid[], null::text[], credential, null::integer, name_words;
end
$$;
revoke all on function public.dispatch_search_builtin_candidates(text, text, tsquery, text[], text[], text, text, timestamptz, timestamptz, jsonb) from public;
grant execute on function public.dispatch_search_builtin_candidates(text, text, tsquery, text[], text[], text, text, timestamptz, timestamptz, jsonb) to dispatch_app;
