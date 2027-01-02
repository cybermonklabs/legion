-- 20270102073100_short_answer_guard_reads_once.up.sql: a new short answer is compared with its node without reading its row again.
--
-- The guard compares the row that started it with the derivation. A later change of the row starts the guard again, with
-- that row. The lock of the item comes first and the comparison in the next statement. Where the comparison fails, the
-- whole guard runs as before, and it alone refuses.
--
-- Rollback: 20270102073100_short_answer_guard_reads_once.down.sql.
create or replace function public.going_requests_guard() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.going_copies_lock('going_requests_follow_graph', new.id);
  if exists (select from public.going_request_copies(new.id) copies
    where (copies.author, copies.project) is not distinct from (new.author, new.project)) then
    return null;
  end if;
  perform public.going_request_guard(new.id);
  return null;
end
$$;
