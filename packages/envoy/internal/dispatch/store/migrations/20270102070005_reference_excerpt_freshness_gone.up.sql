-- 20270102070005_reference_excerpt_freshness_gone.up.sql: each passage is read where its link stands.
--
-- No release at or above the rollback floor reads or writes this table.
--
-- The key fill walks this table. While that fill runs, a server of the release before would stop it at a missing table.
set local lock_timeout = '500ms';
do $$
begin
  if exists (select from public.key_fills where started_at is not null and done_at is distinct from started_at
      and not exists (select from public.key_fills own where own.table_name = 'reference_excerpt_freshness' and own.done_at is not null)) then
    raise exception 'the key fill has begun and has not ended reference_excerpt_freshness' using errcode = '55000';
  end if;
end $$;
insert into public.key_fills (table_name, done_at) values ('reference_excerpt_freshness', now())
on conflict (table_name) do update set done_at = coalesce(key_fills.done_at, excluded.done_at);
-- legion-envoy-vRELEASE_THREE stopped using reference_excerpt_freshness.
-- squawk-ignore ban-drop-table
drop table public.reference_excerpt_freshness;
drop function public.reference_excerpt_freshness_row_security_stamp();
