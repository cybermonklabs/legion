-- 20270101050000_check_states_owe_project_links_first.up.sql: a project's new default repository marks the same issues as
-- before, and no longer tests the address of every link that Dispatch holds.
--
-- The pattern for the address of a pull request costs more than the search for the links of the project's issues, and the
-- planner does not know that. So the links come first, in a part of their own. Their project_key does not find them,
-- because older rows have none yet. Each issue searches its own, so that no plan reads the links of the others.
--
-- One statement marks every issue, in the order of their keys. For a project of 10,400 issues, each of them marked, it took
-- 1.3 s where one call of check_scope_owe_issue for each took 2.0 s.
--
-- create or replace function takes back the owner's rights and the search_path that
-- 20261229060001_check_scope_trigger_owners gave, unless the new text says them again.
--
-- Only the text of a function changes. That locks no table, and an image rollback needs nothing.

create or replace function public.check_states_owe_project() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  with linked as materialized (
    select own.issue_key, own.url from issues i
    cross join lateral (select l.issue_key, l.url from issue_external_links l where l.issue_key = i.key offset 0) own
    where i.project_key = new.key
  ), held as (
    select h.issue_key from pull_request_heads h join issues i on i.key = h.issue_key
    where i.project_key = new.key and h.state = 'open'
    union
    select linked.issue_key from linked
    where linked.url ~ '^https://github\.com/([A-Za-z0-9][A-Za-z0-9_-]{0,38})/([A-Za-z0-9._-]+)/pull/([1-9][0-9]{0,8})$'
  ), marked as (
    insert into check_state_pull_scope_owed (issue_key, generation)
    select held.issue_key, pg_current_xact_id() from held order by held.issue_key
    on conflict do nothing returning issue_key
  )
  insert into check_states_owed (issue_key) select marked.issue_key from marked order by marked.issue_key;
  if found then perform pg_notify('dispatch_check_states_owed', ''); end if;
  return null;
end $$;
