-- replaces: 20261206090012_check_states.up.sql sha256:8dc0a0ee2538159424c159028b69103e723858229fe0b23d2a9c413dc52ee6a5
-- replaces: 20261206090012_check_states.up.sql sha256:e2d47bc6f9eb5992dbfe0491d1ea089f45d3cbfb5b61e808a7b5e25877ff6a53
-- replaces: 20261206090012_check_states.up.sql sha256:5ed2ee94d013f9a964b0091909b9c474aa366c74d47cf979da69058f8cfc363b
-- replaces: 20261206090012_check_states.up.sql sha256:543163726a42db14b90bb7fd7ea183cc3b7a585f41d763ec4b00734ff29208ce
create table check_states_owed (
    id bigint generated always as identity primary key,
    issue_key text not null, -- no foreign key: a mark takes no lock on the issue's row
    due_at timestamptz not null default now(),
    failures bigint not null default 0 check (failures >= 0)
);
create index check_states_owed_issue on check_states_owed (issue_key, id);
create index check_states_owed_due on check_states_owed (due_at);

create table check_states (
    issue_key text not null references issues (key) on delete cascade,
    repo text not null,
    head_sha text not null check (head_sha ~ '^[0-9a-f]{40}$'),
    check_block_id text not null check (check_block_id <> ''),
    check_artifact_id uuid not null,
    -- check_version stays integer: it snapshots a Verification document version, which
    -- Dispatch stores as integer.
    -- squawk-ignore prefer-bigint-over-int
    check_version integer not null,
    state text not null check (state in ('yes', 'no', 'unknown')),
    reason text not null default '',
    roles text[] not null default '{}',
    ci_case text not null default '',
    event_seq bigint not null,
    primary key (issue_key, repo, head_sha, check_block_id)
);

create table check_state_sets (
    issue_key text not null references issues (key) on delete cascade,
    repo text not null,
    head_sha text not null check (head_sha ~ '^[0-9a-f]{40}$'),
    check_artifact_id uuid, -- null: the issue has no Verification document
    checks text[] not null default '{}',
    -- pull_requests stays integer[]: it snapshots pull request numbers, which Dispatch stores
    -- as integer.
    -- squawk-ignore prefer-bigint-over-int
    pull_requests integer[] not null default '{}',
    event_seq bigint not null,
    primary key (issue_key, repo, head_sha)
);

create table check_state_serials (
    issue_key text primary key references issues (key) on delete cascade,
    serial bigint not null check (serial >= 0)
);

create function check_states_owe(p_issue text) returns void language plpgsql as $$
begin
  if p_issue is null then
    return;
  end if;
  insert into check_states_owed (issue_key) values (p_issue);
  perform pg_notify('dispatch_check_states_owed', '');
end $$;

create function check_states_repo_spellings(p_repo text) returns text[] language plpgsql stable as $$
begin
  if p_repo is null then
    return '{}';
  end if;
  return array[lower(p_repo)];
end $$;

create function check_states_issue_repo(p_issue text, out repo text, out too_deep boolean)
language sql stable as $$
  with recursive repo_chain as (
    select i.project_key, i.parent_key, i.repo, 0 as depth
    from issues i where i.key = p_issue
    union all
    select c.project_key, p.parent_key, p.repo, c.depth + 1
    from repo_chain c join issues p on p.key = c.parent_key and p.project_key = c.project_key
    where c.repo is null and c.depth < 32
  )
  select coalesce(max(c.repo), (select d.default_repo from issues i join projects d on d.key = i.project_key where i.key = p_issue)),
         coalesce(bool_or(c.depth = 32 and c.repo is null and c.parent_key is not null), false)
  from repo_chain c
$$;

create function check_states_link_holders(p_spellings text[], p_number integer) returns setof text
language sql stable as $$
  select distinct l.issue_key
  from issue_external_links l
  cross join lateral check_states_issue_repo(l.issue_key) resolved
  where lower(l.url) = any(array(select 'https://github.com/' || s || '/pull/' || p_number from unnest(p_spellings) s))
    and l.url ~ '^https://github\.com/([A-Za-z0-9][A-Za-z0-9_-]{0,38})/([A-Za-z0-9._-]+)/pull/([1-9][0-9]{0,8})$'
    and not coalesce(not resolved.too_deep
                     and (check_states_repo_spellings(resolved.repo))[1] = p_spellings[1], false)
$$;

create function check_states_head_holders(p_spellings text[], p_number integer, p_linked boolean) returns setof text
language sql stable as $$
  select h.issue_key from pull_request_heads h
  where lower(h.repo) = any(p_spellings) and h.number = p_number and h.issue_key is not null
  union
  select holder from check_states_link_holders(p_spellings, p_number) holder where p_linked
$$;

create function check_states_owe_pull_request(p_repo text, p_number integer) returns void language plpgsql as $$
declare
  spellings text[] := check_states_repo_spellings(p_repo);
  winner_state text;
  winner_issue text;
begin
  select w.state, w.issue_key into winner_state, winner_issue
  from pull_request_heads w
  where lower(w.repo) = any(spellings) and w.number = p_number
  order by case when lower(w.repo) = spellings[1] then 0 else 1 end, w.repo
  limit 1;
  if not found or winner_state <> 'open' then
    return;
  end if;
  perform check_states_owe(owed.issue_key)
  from (
    select winner_issue as issue_key
    union
    select holder from check_states_link_holders(spellings, p_number) holder
  ) owed
  where owed.issue_key is not null;
end $$;

create function check_states_owe_result() returns trigger language plpgsql as $$
begin
  perform check_states_owe(new.check_issue_key);
  return null;
end $$;

create function check_states_owe_retraction() returns trigger language plpgsql as $$
begin
  perform check_states_owe(r.check_issue_key) from check_results r where r.id = new.result_id;
  return null;
end $$;

create function check_states_owe_check_block() returns trigger language plpgsql as $$
declare
  owed text;
begin
  select a.issue_key into owed from artifacts a
  where a.id = coalesce(new.artifact_id, old.artifact_id)
    and (a.role = 'verification' or (a.role is null and a.issue_key is not null and a.slug = 'verification-md'));
  perform check_states_owe(owed);
  return null;
end $$;

create function check_states_owe_head() returns trigger language plpgsql as $$
declare
  owed text[] := '{}';
  spellings text[];
  linked boolean := false;
begin
  if tg_op in ('UPDATE', 'DELETE') then
    linked := old.state in ('open', 'merged');
  end if;
  if tg_op in ('INSERT', 'UPDATE') then
    linked := linked or new.state in ('open', 'merged');
  end if;
  if tg_op = 'UPDATE' and old.repo = new.repo and old.number = new.number then
    owed := array[old.issue_key, new.issue_key] || array(select check_states_head_holders(
      check_states_repo_spellings(new.repo), new.number, linked));
  else
    if tg_op in ('UPDATE', 'DELETE') then
      owed := owed || old.issue_key || array(select check_states_head_holders(
        check_states_repo_spellings(old.repo), old.number, linked));
    end if;
    if tg_op in ('INSERT', 'UPDATE') then
      spellings := check_states_repo_spellings(new.repo);
      owed := owed || new.issue_key || array(select check_states_head_holders(spellings, new.number,
        linked
        or (tg_op = 'INSERT' and exists (
          select 1 from pull_request_heads h
          where lower(h.repo) = any(spellings) and h.number = new.number and h.repo <> new.repo
            and h.state in ('open', 'merged')))));
    end if;
  end if;
  perform check_states_owe(o.issue_key)
  from (select distinct unnest(owed) as issue_key) o
  where o.issue_key is not null;
  return null;
end $$;

create function check_states_owe_external_link() returns trigger language plpgsql as $$
declare
  pull_request constant text := '^https://github\.com/([A-Za-z0-9][A-Za-z0-9_-]{0,38})/([A-Za-z0-9._-]+)/pull/([1-9][0-9]{0,8})$';
  owed text[] := '{}';
begin
  if tg_op in ('UPDATE', 'DELETE') then
    if old.url ~ pull_request then
      owed := owed || old.issue_key;
    end if;
  end if;
  if tg_op in ('INSERT', 'UPDATE') then
    if new.url ~ pull_request then
      owed := owed || new.issue_key;
    end if;
  end if;
  perform check_states_owe(o.issue_key)
  from (select distinct unnest(owed) as issue_key) o
  where o.issue_key is not null;
  return null;
end $$;

create function check_states_owe_issue_tree() returns trigger language plpgsql as $$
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

create function check_states_owe_project() returns trigger language plpgsql as $$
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

create function check_states_owe_former_head() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    perform check_states_owe_pull_request(old.repo, old.number);
  else
    perform check_states_owe_pull_request(new.repo, new.number);
  end if;
  return null;
end $$;
