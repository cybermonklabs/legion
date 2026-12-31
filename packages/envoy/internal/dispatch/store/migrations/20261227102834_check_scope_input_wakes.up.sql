-- Kept separately from the ordinary queue so an older publisher cannot
-- consume an applicability change without publishing the new scope.
-- Each producer transaction leaves its own row. It must not wait for the
-- publisher's row lock while it still needs the issue's event lock.
--
-- A scope is each pull request's repository, number, branch and checks at a
-- head, with the selected Verification version. These writes leave a mark in
-- the writer's transaction: a pull request's head, former heads, fork claim
-- and window fact, a merge-window repository, an issue's link to a pull
-- request, an issue's repository, parent or project, a project's default
-- repository or approval requirement, a new Verification version, and an
-- approval decision on a Verification document.
create table check_state_pull_scope_owed (
  issue_key text not null, -- Like check_states_owed, a mark must not lock the issue row.
  generation xid8 not null,
  primary key (issue_key, generation)
);

create function check_scope_owe_issue(p_issue text) returns void language plpgsql as $$
begin
  insert into check_state_pull_scope_owed (issue_key, generation)
  select i.key, pg_current_xact_id() from issues i where i.key = p_issue
  on conflict do nothing;
  if found then perform check_states_owe(p_issue); end if;
end;
$$;

create function check_scope_owe_document_version() returns trigger language plpgsql as $$
declare issue text;
begin
  select a.issue_key into issue from artifacts a
  where a.id = new.artifact_id and a.issue_key is not null
    and (a.role = 'verification' or (a.role is null and a.slug = 'verification-md'));
  perform check_scope_owe_issue(issue);
  return null;
end;
$$;

create trigger check_scope_owe_document_version after insert on artifact_versions
  for each row execute function check_scope_owe_document_version();

create function check_scope_owe_pull(p_repo text, p_number integer, p_linked boolean default false) returns void language sql as $$
  select check_scope_owe_issue(holder)
  from check_states_head_holders(check_states_repo_spellings(p_repo), p_number,
    p_linked or exists (select from pull_request_heads h
                        where lower(h.repo) = any(check_states_repo_spellings(p_repo))
                          and h.number = p_number and h.state in ('open', 'merged'))) holder
  order by holder
$$;

create function check_scope_owe_applicability() returns trigger language plpgsql as $$
begin
  if tg_op <> 'INSERT' then perform check_scope_owe_pull(old.repo, old.number); end if;
  if tg_op = 'INSERT' or tg_op = 'UPDATE' and (old.repo, old.number) is distinct from (new.repo, new.number) then
    perform check_scope_owe_pull(new.repo, new.number);
  end if;
  return null;
end;
$$;

create function check_scope_owe_head() returns trigger language plpgsql as $$
declare linked boolean := false;
begin
  if tg_op <> 'INSERT' then
    linked := old.state in ('open', 'merged');
    perform check_scope_owe_issue(old.issue_key);
  end if;
  if tg_op <> 'DELETE' then
    linked := linked or new.state in ('open', 'merged');
    perform check_scope_owe_issue(new.issue_key);
  end if;
  if tg_op <> 'INSERT' then perform check_scope_owe_pull(old.repo, old.number, linked); end if;
  if tg_op = 'INSERT' or tg_op = 'UPDATE' and (old.repo, old.number) is distinct from (new.repo, new.number) then
    perform check_scope_owe_pull(new.repo, new.number, linked);
  end if;
  return null;
end;
$$;

create trigger check_scope_owe_head_insert after insert on pull_request_heads
  for each row execute function check_scope_owe_head();
create trigger check_scope_owe_head_update after update on pull_request_heads
  for each row when ((old.repo, old.number, old.head_sha, old.state, old.issue_key, old.head_ref,
                      old.read_via, old.closed_at, old.opened_at, old.attribution_complete, old.attribution_source)
    is distinct from (new.repo, new.number, new.head_sha, new.state, new.issue_key, new.head_ref,
                      new.read_via, new.closed_at, new.opened_at, new.attribution_complete, new.attribution_source))
  execute function check_scope_owe_head();
create trigger check_scope_owe_head_delete after delete on pull_request_heads
  for each row execute function check_scope_owe_head();
create trigger check_scope_owe_former_head after insert or delete or update of repo, number, head_sha, event_at
  on pull_request_former_heads for each row execute function check_scope_owe_applicability();

create function check_scope_owe_repo_window(p_repo text) returns void language sql as $$
  select check_scope_owe_pull(f.repo, f.number)
  from pull_request_window_facts f
  where f.repo = p_repo and f.cross_repository is not null
  order by f.number
$$;

create function check_scope_owe_window_repository() returns trigger language plpgsql as $$
begin
  if tg_op <> 'INSERT' then perform check_scope_owe_repo_window(old.repo); end if;
  if tg_op = 'INSERT' or tg_op = 'UPDATE' and old.repo is distinct from new.repo then
    perform check_scope_owe_repo_window(new.repo);
  end if;
  return null;
end;
$$;

create trigger check_scope_owe_window_repository after insert or delete or update of repo on merge_window_repositories
  for each row execute function check_scope_owe_window_repository();

create function check_scope_owe_link() returns trigger language plpgsql as $$
declare pattern constant text := '^https://github\.com/[^/]+/[^/]+/pull/[1-9][0-9]*$';
begin
  if tg_op <> 'INSERT' and old.url ~ pattern then perform check_scope_owe_issue(old.issue_key); end if;
  if tg_op <> 'DELETE' and new.url ~ pattern then perform check_scope_owe_issue(new.issue_key); end if;
  return null;
end;
$$;

create trigger check_scope_owe_link after insert or delete or update of issue_key, url on issue_external_links
  for each row execute function check_scope_owe_link();

create trigger check_scope_owe_fork_claim_insert after insert on merge_bot_pull_request_claims
  for each row execute function check_scope_owe_applicability();
create trigger check_scope_owe_fork_claim_update after update of head_in_repo on merge_bot_pull_request_claims
  for each row when (old.head_in_repo is distinct from new.head_in_repo) execute function check_scope_owe_applicability();
create trigger check_scope_owe_fork_claim_delete after delete on merge_bot_pull_request_claims
  for each row execute function check_scope_owe_applicability();

create trigger check_scope_owe_fork_window_insert after insert on pull_request_window_facts
  for each row when (new.cross_repository is not null) execute function check_scope_owe_applicability();
create trigger check_scope_owe_fork_window_update after update of cross_repository on pull_request_window_facts
  for each row when (old.cross_repository is distinct from new.cross_repository) execute function check_scope_owe_applicability();
create trigger check_scope_owe_fork_window_delete after delete on pull_request_window_facts
  for each row when (old.cross_repository is not null) execute function check_scope_owe_applicability();

-- The issue, project and approval inputs keep their ordinary triggers
-- (20261206090022, 20261206090023, 20261224044158, 20261224044251 and
-- 20261224044338). An older publisher drains their marks and clears their
-- stamps without publishing scope, so each trigger function now marks the
-- same issues through check_scope_owe_issue, which also leaves the ordinary
-- mark. Nothing else in the bodies changes. Replacing a function locks no
-- table, so this migration takes no lock on issues, projects or
-- artifact_reviews.
create or replace function check_states_owe_issue_tree() returns trigger language plpgsql as $$
begin
  perform check_scope_owe_issue(below.key)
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

create or replace function check_states_owe_project() returns trigger language plpgsql as $$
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
    perform check_scope_owe_issue(owed);
  end if;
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
    perform check_scope_owe_issue(owed);
  end loop;
  return null;
end $$;

create or replace function check_states_owe_reparented_approval() returns trigger language plpgsql as $$
begin
  insert into check_state_serials (issue_key, serial, parent_verification_owed)
    values (new.key, 0, pg_current_xact_id())
    on conflict (issue_key) do update set parent_verification_owed = excluded.parent_verification_owed;
  perform check_scope_owe_issue(new.key);
  return null;
end $$;
