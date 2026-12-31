/* read only: for every search of the last lanes that asked for a second connection, whether it got one
beside the loaded copy */
select 'SECONDS', count(*), min(searched_at), max(searched_at) from public.search_records where searched_at > '2026-12-31 18:55+00';
select 'SECOND', r.id, s->>'outcome', s->>'us' from public.search_records r, jsonb_array_elements(r.steps::jsonb) s where r.searched_at > '2026-12-31 18:55+00' and s->>'name' = 'second_connection' order by r.searched_at;
