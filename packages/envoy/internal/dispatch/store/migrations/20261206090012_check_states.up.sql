-- replaces: 20261206090012_check_states.up.sql sha256:8dc0a0ee2538159424c159028b69103e723858229fe0b23d2a9c413dc52ee6a5
-- replaces: 20261206090012_check_states.up.sql sha256:e2d47bc6f9eb5992dbfe0491d1ea089f45d3cbfb5b61e808a7b5e25877ff6a53
-- replaces: 20261206090012_check_states.up.sql sha256:5ed2ee94d013f9a964b0091909b9c474aa366c74d47cf979da69058f8cfc363b
-- replaces: 20261206090012_check_states.up.sql sha256:543163726a42db14b90bb7fd7ea183cc3b7a585f41d763ec4b00734ff29208ce
-- 20261206090012_check_states.up.sql
--
-- The state of each `before_merge` check at each open head of an issue's open pull requests, and
-- at each former head of an open pull request, as Dispatch last published it in a
-- check.state_changed event, and the marks that say an issue's states may have changed since.
--
--   check_states_owed    one row per mark: a write to a table a state is computed from marks the
--                        issue owed, in the writer's own transaction (check_states_owe). The
--                        settler reads the marks of an issue that are due (due_at <= now()) and
--                        deletes the ones it read, by id, in the transaction that appends their
--                        events. failures counts the failed reads of CI evidence behind a mark the
--                        settler inserted itself, due later, to read again. No unique key on the
--                        issue and no foreign key: a mark waits on no other mark, and it takes no
--                        lock on the issue's row.
--   check_states         one row per issue, repository, head and check: the state the settler
--                        last published there, with the seq of the event that carried it, and the
--                        Verification document and the check's version it was computed from.
--   check_state_sets     one row per issue, repository and head: the block ids of the issue's
--                        `before_merge` checks the last event at that head named (checks), empty
--                        for a head with no check, and the pull requests it named, with the seq of
--                        that event. check_artifact_id is null where the issue has no Verification
--                        document. Only the settler writes the two tables, under the issue's
--                        lease, so a settle compares each computed state and each head's set of
--                        checks with the newest one published.
--   check_state_serials  one row per issue: how many check.state_changed events it holds, the
--                        serial the newest one carries.
--
-- A later release (PR #9655) withheld check.state_changed, since its rollback target knew no such
-- type: its settler appended no such event, stored event_seq 0 on every check_states and
-- check_state_sets row it wrote, and wrote no row to check_state_serials.
--
-- A later release (PR #10060) appended check.state_changed again: its settler published each row a
-- withholding release had stored and stored in it the seq of the event that carried it, and
-- 20261217070053 and 20261217070054 index the rows still at event_seq 0.
--
-- check_states_owe(p_issue) marks an issue owed and notifies dispatch_check_states_owed, which
-- Postgres delivers at the writer's commit and never for a rollback, and which wakes the settler.
-- A null issue marks nothing: a pull request no issue holds, a block of a document that is no
-- Verification document.
--
-- check_states_repo_spellings(p_repo) is p_repo lower-cased, alone in an array, and an empty array
-- for a null p_repo: every spelling of p_repo that differs in letter case alone compares equal to
-- it, and a caller reads a pull request's rows, links and former heads by lower(repo) = any of it.
--
-- check_states_issue_repo(p_issue) is the repository an issue resolves to and whether its walk
-- ran out of depth, by refs.IssueRepoTerms' rule: the issue's own repo, else the nearest issue
-- above it of the issue's own project that names one, climbing only while no issue below names
-- one, 32 links at most (refs.IssueDepthCap), else the project's default repository.
--
-- check_states_link_holders(p_spellings, p_number) is each issue whose external link names the
-- pull request p_number of the repository p_spellings spells (check_states_repo_spellings), as
-- a link that matches `^https://github\.com/<owner>/<name>/pull/<n>$` with the scheme, the host
-- and `/pull/` in lower case and the owner and name in any letter case, and which does not
-- resolve to that repository (delivery's attributionHeld: the two names compared without case,
-- and an issue whose walk ran out of depth held to no repository): the issues the settler counts
-- such a pull request a head of. The form is narrower than the one delivery's
-- linkedPullRequestTerms reads (pullRequestURLPattern), which takes the scheme and the host in
-- any letter case, so this function returns no issue for a link spelled `HTTPS://GitHub.com/...`.
--
-- check_states_head_holders(p_spellings, p_number, p_linked) is the issue of every
-- pull_request_heads row of that pull request in any of those spellings, and, where p_linked, its
-- link holders above.
--
-- check_states_owe_pull_request(p_repo, p_number) marks the issues that hold an open pull request,
-- for a write that has no row of its own (a settlement of its CI, a write of its record, a former
-- head): it reads the one row of the pull request that wins across its spellings, the first in the
-- order of the repository, as the settler and the CI reconcile read it, and marks nothing unless
-- that row is open. It then marks that row's issue, never a losing row's, and the link holders.
-- Its parameters carry the p_ prefix so that no column shadows them.
--
-- The trigger functions below mark the issue a row of each watched table belongs to; the
-- migrations after this one attach them, one table each:
--   check_states_owe_result        a result of check_results: its check's issue.
--   check_states_owe_retraction    a retraction: the check's issue of the result it retracts.
--   check_states_owe_check_block   a check block of a Verification document: the document's
--                                  issue, where the document's role is 'verification', or it has
--                                  no role, belongs to an issue and its slug is
--                                  'verification-md'. The server's documentRolePredicate for the
--                                  verification role (api/artifacts.go) also leaves out a retired
--                                  document of no role; this function still marks its issue.
--   check_states_owe_head          a pull_request_heads row inserted, changed or deleted: the
--                                  issue it belonged to and the one it belongs to now, the issue
--                                  of every row of the pull request under another spelling (a row
--                                  under another letter case that an insert displaces), and the
--                                  link holders, where the row was or is open or merged, or where
--                                  an insert displaces such a row: a merged pull request is a
--                                  placement basis of a result at its head.
--   check_states_owe_external_link a link naming a pull request inserted, changed or deleted: its
--                                  issue, before and after.
--   check_states_owe_issue_tree    an issue's repository, parent or project changed: it and each
--                                  issue below it whose walk climbs to it (no issue between them
--                                  names a repository, 32 links at most), where that issue holds
--                                  an open attributed head or a link naming a pull request, since
--                                  the repository each resolves to decides which links admit a
--                                  head and where a result naming no repository is placed.
--   check_states_owe_project       a project's default repository changed: each issue of the
--                                  project that holds an open attributed head or a link naming a
--                                  pull request.
--   check_states_owe_former_head   a former head inserted or deleted: check_states_owe_pull_request
--                                  of its pull request.
--
-- New tables and functions: nothing existing is read or rewritten, and the release before this
-- one neither reads nor writes them, so it rolls beside this one
-- (internal/dispatch/store/README.md, "Rolling releases"). The foreign keys to issues take SHARE
-- ROW EXCLUSIVE on issues for the catalog write.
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
