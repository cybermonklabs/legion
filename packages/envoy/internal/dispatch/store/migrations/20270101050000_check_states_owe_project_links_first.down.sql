create or replace function public.check_states_owe_project() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform check_scope_owe_issue(held.issue_key)
  from (
    select h.issue_key from pull_request_heads h join issues i on i.key = h.issue_key
    where i.project_key = new.key and h.state = 'open'
    union
    select l.issue_key from issue_external_links l join issues i on i.key = l.issue_key
    where i.project_key = new.key
      and l.url ~ '^https://github\.com/([A-Za-z0-9][A-Za-z0-9_-]{0,38})/([A-Za-z0-9._-]+)/pull/([1-9][0-9]{0,8})$'
  ) held;
  return null;
end $$;

delete from public.schema_migrations where version = 20270101050000;
