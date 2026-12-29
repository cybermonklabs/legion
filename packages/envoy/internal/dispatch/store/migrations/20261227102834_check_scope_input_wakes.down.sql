-- Restore the bodies the earlier migrations wrote before check_scope_owe_issue is dropped.
create or replace function check_states_owe_reparented_approval() returns trigger language plpgsql as $$
begin
  insert into check_state_serials (issue_key, serial, parent_verification_owed)
    values (new.key, 0, pg_current_xact_id())
    on conflict (issue_key) do update set parent_verification_owed = excluded.parent_verification_owed;
  perform pg_notify('dispatch_check_states_owed', '');
  return null;
end $$;

create or replace function check_states_owe_project_approval_requirement() returns trigger language plpgsql as $$
declare
  owed text;
begin
  for owed in
    insert into check_state_serials (issue_key, serial, basis_owed)
      select i.key, 0, pg_current_xact_id()
      from issues i where i.project_key = new.key and (
        exists (select 1 from check_state_sets s where s.issue_key = i.key) or
        exists (select 1 from pull_request_heads h where h.issue_key = i.key and h.state = 'open') or
        exists (select 1 from issue_external_links l where l.issue_key = i.key
          and l.url ~ '^https://github\.com/([A-Za-z0-9][A-Za-z0-9_-]{0,38})/([A-Za-z0-9._-]+)/pull/([1-9][0-9]{0,8})$')
      )
      order by i.key
      on conflict (issue_key) do update set basis_owed = excluded.basis_owed
      returning issue_key
  loop
    perform check_states_owe(owed);
  end loop;
  return null;
end $$;

create or replace function check_states_owe_verification_approval() returns trigger language plpgsql as $$
declare
  owed text;
begin
  select a.issue_key into owed from artifacts a
  where a.id = new.artifact_id
    and (a.role = 'verification' or (a.role is null and a.issue_key is not null and a.slug = 'verification-md'));
  if owed is not null then
    insert into check_state_serials (issue_key, serial, basis_owed)
      values (owed, 0, pg_current_xact_id())
      on conflict (issue_key) do update set basis_owed = excluded.basis_owed;
    perform check_states_owe(owed);
  end if;
  return null;
end $$;

create or replace function check_states_owe_project() returns trigger language plpgsql as $$
begin
  perform check_states_owe(held.issue_key)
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

create or replace function check_states_owe_issue_tree() returns trigger language plpgsql as $$
begin
  perform check_states_owe(below.key)
  from (
    with recursive tree as (
      select new.key as key, p.project_key, 0 as depth
      from (select old.project_key union select new.project_key) p
      union all
      select c.key, t.project_key, t.depth + 1
      from tree t join issues c on c.parent_key = t.key and c.project_key = t.project_key
      where c.repo is null and t.depth < 32
    )
    select distinct tree.key from tree
    where exists (select 1 from pull_request_heads h where h.issue_key = tree.key and h.state = 'open')
       or exists (select 1 from issue_external_links l where l.issue_key = tree.key
                  and l.url ~ '^https://github\.com/([A-Za-z0-9][A-Za-z0-9_-]{0,38})/([A-Za-z0-9._-]+)/pull/([1-9][0-9]{0,8})$')
  ) below;
  return null;
end $$;

drop trigger check_scope_owe_fork_window_delete on pull_request_window_facts;
drop trigger check_scope_owe_fork_window_update on pull_request_window_facts;
drop trigger check_scope_owe_fork_window_insert on pull_request_window_facts;
drop trigger check_scope_owe_fork_claim_delete on merge_bot_pull_request_claims;
drop trigger check_scope_owe_fork_claim_update on merge_bot_pull_request_claims;
drop trigger check_scope_owe_fork_claim_insert on merge_bot_pull_request_claims;
drop trigger check_scope_owe_link on issue_external_links;
drop trigger check_scope_owe_window_repository on merge_window_repositories;
drop trigger check_scope_owe_former_head on pull_request_former_heads;
drop trigger check_scope_owe_head_delete on pull_request_heads;
drop trigger check_scope_owe_head_update on pull_request_heads;
drop trigger check_scope_owe_head_insert on pull_request_heads;
drop trigger check_scope_owe_document_version on artifact_versions;
drop function check_scope_owe_document_version();
drop function check_scope_owe_link();
drop function check_scope_owe_window_repository();
drop function check_scope_owe_repo_window(text);
drop function check_scope_owe_head();
drop function check_scope_owe_applicability();
drop function check_scope_owe_pull(text, integer, boolean);
drop function check_scope_owe_issue(text);
drop table check_state_pull_scope_owed;
