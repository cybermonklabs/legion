-- The key fill walks comment_fallback_copies and event_write_ids no more, and two later files drop them. This file comes first,
-- because it locks neither.
--
-- Each row of key_fills stays, as ended: a server of an earlier release adds a missing one again at each start, and the fill
-- would then never count as done. It gets both times, because the fill of an earlier release passes over a step at once only
-- where the row has both.
insert into public.key_fills as fill (table_name, started_at, done_at)
  values ('comment_fallback_copies', now(), now()), ('event_write_ids', now(), now())
  on conflict (table_name) do update
    set started_at = coalesce(fill.started_at, excluded.started_at), done_at = coalesce(fill.done_at, excluded.done_at);
