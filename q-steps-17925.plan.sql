-- q-steps-17925: the server's own steps of each search of the lane p-ends-17925, on both programs' databases. Reads only.
/*
beside nothing: it only reads
*/
\pset pager off
\pset tuples_only on
\pset format unaligned
\pset fieldsep ' '
\connect z_own_before
select 'before', id, total_us, coalesce(embed_us, 0), to_char(searched_at at time zone 'utc', 'HH24:MI:SS.MS'), (select string_agg(s.v->>'name' || ':' || (s.v->>'us') || ':' || coalesce(s.v->>'outcome', '') || ':' || coalesce(s.v->>'path', ''), ',' order by s.o) from jsonb_array_elements(steps) with ordinality s(v, o)) from public.search_records where searched_at > now() - interval '3 hours' order by searched_at;
\connect z_own_ends
select 'ends', id, total_us, coalesce(embed_us, 0), to_char(searched_at at time zone 'utc', 'HH24:MI:SS.MS'), (select string_agg(s.v->>'name' || ':' || (s.v->>'us') || ':' || coalesce(s.v->>'outcome', '') || ':' || coalesce(s.v->>'path', ''), ',' order by s.o) from jsonb_array_elements(steps) with ordinality s(v, o)) from public.search_records where searched_at > now() - interval '3 hours' order by searched_at;
