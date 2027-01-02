-- Gives both functions the notification back. No release needs it: each reads the marks once a second. So a rollback of the
-- image needs no run of this file. Stop each build that holds the up file first, or it runs that file again at its next
-- boot.
-- Run as the migration login with libpq connection variables:
-- PGOPTIONS='-c statement_timeout=0 -c lock_timeout=5s -c search_path=public' \
--   psql -v ON_ERROR_STOP=1 -f <this-file>
-- This file owns its transaction; omit --single-transaction. Run it again when it ends on the lock timeout.
begin;
set local lock_timeout = '1s';

create or replace function public.search_upkeep_emit_count(p_kind text, p_items bigint) returns void
language plpgsql as $$
begin
  if p_items <> 0 then
    insert into public.search_upkeep_marks (source, kind, items) values ('count', p_kind, p_items);
    perform pg_catalog.pg_notify('dispatch_upkeep', '');
  end if;
end $$;

create or replace function public.search_upkeep_emit_issue_text(p_keys text[]) returns void
language plpgsql as $$
begin
  insert into public.search_upkeep_marks (source, kind, key, title, version_id, spec_version)
  select 'issue_text', 'issue', k.key, i.title, v.id, v.number
  from (select distinct key from pg_catalog.unnest(p_keys) as keys(key) where key is not null) k
  left join public.issues i on i.key = k.key
  left join lateral (
    select av.id, av.number from public.artifacts a
    join public.artifact_versions av on av.artifact_id = a.id
    where a.issue_key = i.key and a.is_primary order by av.number desc limit 1
  ) v on true
  order by k.key;
  if found then
    perform pg_catalog.pg_notify('dispatch_upkeep', '');
  end if;
end $$;

delete from public.schema_migrations where version = 20270102071500;
commit;
