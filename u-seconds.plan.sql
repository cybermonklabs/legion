/* read only: for every search of the last lanes, when it was asked, and whether it asked for a second connection and got one
beside the loaded copy */
select 'SECONDS', count(*), min(searched_at), max(searched_at) from public.search_records where searched_at > '2026-12-31 18:55+00';
select 'SECOND', r.id, to_char(r.searched_at at time zone 'UTC', 'HH24:MI:SS.MS'), coalesce((select string_agg(s->>'outcome' || ' ' || (s->>'us'), ' ') from jsonb_array_elements(case when jsonb_typeof(r.steps) = 'array' then r.steps else '[]'::jsonb end) s where s->>'name' = 'second_connection'), 'not asked') from public.search_records r where r.searched_at > '2026-12-31 18:55+00' order by r.searched_at;
