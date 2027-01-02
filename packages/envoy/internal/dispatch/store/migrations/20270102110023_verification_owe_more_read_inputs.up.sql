-- 20270102110023_verification_owe_more_read_inputs.up.sql: the functions that mark an issue owed
-- to the verification writer where more inputs that its decision reads change: the live text and
-- the kept check texts of a Verification document, the CI record at a head and its checks map, the
-- head-row columns and links that the task workflow reads, the default branch that it chooses, a
-- pull request's former heads, and a verified opening reference.
--
-- Each trigger function runs as its owner, so a caller whose reads a policy limits still marks
-- every issue that its write moves, and none is open to PUBLIC. verification_owe_open_heads runs
-- with its caller's rights, as the settler's marking of every open head beside it does. The
-- triggers that call them come in the migrations after this one, one migration for each input
-- table, since each takes that table's SHARE ROW EXCLUSIVE lock.
--
-- Locks. This file makes functions alone and locks no table. The functions read the input tables
-- when they run, not here.
--
-- The way back is an image rollback alone: the release before reads no owed mark of the writer.
-- The down file drops the functions, after the trigger migrations' down files.

-- verification_owe_documents marks the issue of each document in p_documents that plays, or played,
-- an issue's Verification role (inboxsql.DocumentRolePredicate), in issue key order.
create function verification_owe_documents(p_documents uuid[]) returns void language sql as $$
  select verification_owe(a.issue_key) from artifacts a
  where a.id = any(p_documents) and a.issue_key is not null
    and (a.role = 'verification' or a.role is null and a.slug = 'verification-md')
  order by a.issue_key
$$;

-- verification_owe_pull_request_readers marks each issue whose task workflow reads a pull request
-- whatever issue its head row names: the issue whose task binds it (workflow_task_pull_requests),
-- and each issue whose link names it, as a pull request or by its issue number, which is how an
-- issue's opening reference names it (workflowstore.ReadOpeningGitHubReference).
create function verification_owe_pull_request_readers(p_repo text, p_number integer) returns void language plpgsql as $$
begin
  if p_repo is null or p_number is null then
    return;
  end if;
  perform verification_owe(reader.issue_key)
  from (select b.issue_key from workflow_task_pull_requests b
        where b.repo = lower(p_repo) and b.number = p_number
        union
        select l.issue_key from issue_external_links l
        where lower(l.url) in ('https://github.com/' || lower(p_repo) || '/pull/' || p_number,
                               'https://github.com/' || lower(p_repo) || '/issues/' || p_number)) reader
  order by reader.issue_key;
end $$;

-- verification_owe_open_heads marks the issue that owns each open pull request, in issue key order:
-- cievents.MarkOpenHeadsOwed calls it where the CI record's answer at every head may change with no
-- fact of a head.
create function verification_owe_open_heads() returns void language sql as $$
  select verification_owe(owner.issue_key)
  from (select distinct verification_pr_issue(h.repo, h.number) as issue_key
        from pull_request_heads h where h.state = 'open') owner
  where owner.issue_key is not null
  order by owner.issue_key
$$;

-- verification_chosen_default_branch is the default branch that a task reads for a repository
-- (store.RepositoryDefaultBranch): the cached branch where its read is at least as new as the merge
-- window's, or where the window holds no row, and the window's branch otherwise.
create function verification_chosen_default_branch(p_window_read_at timestamptz, p_window_branch text,
    p_cached_read_at timestamptz, p_cached_branch text) returns text language sql immutable as $$
  select case when p_window_read_at is null or p_cached_read_at >= p_window_read_at
    then p_cached_branch else p_window_branch end
$$;

-- A browser edit that changes a document's text marks the issue of a Verification document among
-- the edited documents: the writer reads its live text while it holds no approved version
-- (core.LiveCheckBlocks).
create function verification_owe_on_doc_updates() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform verification_owe_documents(array(select distinct u.artifact_id from next_updates u where u.content_changed));
  return null;
end
$$;
revoke all on function verification_owe_on_doc_updates() from public;

-- A kept check text that comes or changes marks the issue of its Verification document: the writer
-- reads a check's text at an earlier version (core.ApprovedCheckHistorySQL).
create function verification_owe_on_document_block_texts() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'INSERT' then
    perform verification_owe_documents(array(select distinct n.artifact_id from next_texts n));
  else
    perform verification_owe_documents(array(
      select distinct artifact_id
      from next_texts n full join previous_texts p using (artifact_id, block_id, version)
      where n.text is distinct from p.text));
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_document_block_texts() from public;

-- A version recorded as indexed marks the issue of its Verification document: the writer recovers
-- the text of a version that holds no index from the stored version (core's
-- storedCheckVersionTree).
create function verification_owe_on_document_indexed_versions() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform verification_owe_documents(array(select distinct n.artifact_id from next_versions n));
  return null;
end
$$;
revoke all on function verification_owe_on_document_indexed_versions() from public;

-- An advance of a head's CI evidence generation (cievents.MarkOwed) marks, in issue key order, the
-- issue of each pull request whose current or former head it is, open or not: the writer reads the
-- CI record at each head of an issue's pull requests (core.readCIRecordAt, bridgeCIHeads). The rows
-- keyed by the repository's id ('id:<n>') stand beside the rows of its name in the same statement.
create function verification_owe_on_ci_head_evidence() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform verification_owe(held.issue_key)
  from (
    with heads as (select distinct e.repo, e.head_sha from next_evidence e where e.repo not like 'id:%')
    select verification_pr_issue(h.repo, h.number) as issue_key
    from heads e join pull_request_heads h on lower(h.repo) = lower(e.repo) and h.head_sha = e.head_sha
    union
    select verification_pr_issue(f.repo, f.number)
    from heads e join pull_request_former_heads f on lower(f.repo) = lower(e.repo) and f.head_sha = e.head_sha
  ) held
  where held.issue_key is not null
  order by held.issue_key;
  return null;
end
$$;
revoke all on function verification_owe_on_ci_head_evidence() from public;

-- A repository's CI checks map that comes, changes or retires marks each issue with an open pull
-- request of the repository, before and after: the writer reads the map that the head row names
-- (cichecks.ReadHeads).
create function verification_owe_on_ci_check_map_heads() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    perform verification_owe_repository(old.repo);
  end if;
  if tg_op = 'INSERT' or tg_op = 'UPDATE' and old.repo is distinct from new.repo then
    perform verification_owe_repository(new.repo);
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_ci_check_map_heads() from public;

-- A head row marks, before and after, the issues that read its pull request whatever issue the row
-- names (verification_owe_pull_request_readers), where the row comes or goes, or its repository,
-- number, head, base, state, issue, head branch, read repository or repository proof moves: the
-- columns whose marks of the row's own issues the earlier head-row trigger (20270102060005) keeps.
-- It marks the row's own issues and the open pull requests at its head too where a column that the
-- task workflow reads and that trigger does not watch moves: the merge commit and time, the
-- attribution's completeness, the GitHub ids, the base commit and its proof, and the opening and
-- closing times. And where the row's fact time moves across the creation of an issue whose link
-- names the pull request by its issue number, it marks that issue: an unverified opening reference
-- counts the pull request only where the row's facts are newer than the issue
-- (workflowstore.ReadOpeningGitHubReference).
create function verification_owe_on_pull_request_heads_read() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  readers_moved boolean := tg_op <> 'UPDATE';
  read_moved boolean := false;
begin
  if tg_op = 'UPDATE' then
    readers_moved := (old.repo, old.number, old.head_sha, old.base_ref, old.state, old.issue_key, old.head_ref, old.read_via)
      is distinct from (new.repo, new.number, new.head_sha, new.base_ref, new.state, new.issue_key, new.head_ref, new.read_via);
    if not readers_moved
       and (old.event_at, old.checked_at, old.verified_head_repository, old.verified_repository_head_sha,
            old.verified_repository_event_at)
           is distinct from (new.event_at, new.checked_at, new.verified_head_repository, new.verified_repository_head_sha,
            new.verified_repository_event_at) then
      readers_moved := verification_repository_proof(old.repo, old.head_sha, old.event_at, old.checked_at,
          old.verified_head_repository, old.verified_repository_head_sha, old.verified_repository_event_at,
          verification_proof_claim(old.repo, old.number, old.head_sha, old.event_at),
          verification_proof_cross(old.repo, old.number, old.head_sha, old.event_at, null, null, null, null, null))
        is distinct from verification_repository_proof(new.repo, new.head_sha, new.event_at, new.checked_at,
          new.verified_head_repository, new.verified_repository_head_sha, new.verified_repository_event_at,
          verification_proof_claim(new.repo, new.number, new.head_sha, new.event_at),
          verification_proof_cross(new.repo, new.number, new.head_sha, new.event_at, null, null, null, null, null));
    end if;
    read_moved := (old.attribution_complete, old.merge_commit_sha, old.merged_at, old.pull_repository_id,
        old.pull_request_id, old.opened_at, old.closed_at, old.base_sha, old.base_sha_head, old.base_sha_ref,
        old.base_sha_event_at, old.base_sha_unordered)
      is distinct from (new.attribution_complete, new.merge_commit_sha, new.merged_at, new.pull_repository_id,
        new.pull_request_id, new.opened_at, new.closed_at, new.base_sha, new.base_sha_head, new.base_sha_ref,
        new.base_sha_event_at, new.base_sha_unordered);
  end if;
  if read_moved then
    perform verification_owe(old.issue_key);
    perform verification_owe(verification_pr_issue(old.repo, old.number));
    perform verification_owe_pull_request(old.repo, old.number);
    if (old.repo, old.number, old.issue_key) is distinct from (new.repo, new.number, new.issue_key) then
      perform verification_owe(new.issue_key);
      perform verification_owe(verification_pr_issue(new.repo, new.number));
      perform verification_owe_pull_request(new.repo, new.number);
    end if;
  end if;
  if readers_moved or read_moved then
    if tg_op <> 'INSERT' then
      perform verification_owe_pull_request_readers(old.repo, old.number);
    end if;
    if tg_op <> 'DELETE' and (tg_op = 'INSERT' or (lower(old.repo), old.number) is distinct from (lower(new.repo), new.number)) then
      perform verification_owe_pull_request_readers(new.repo, new.number);
    end if;
  end if;
  if tg_op = 'UPDATE' and old.facts_at is distinct from new.facts_at then
    perform verification_owe(l.issue_key)
    from issue_external_links l
    where lower(l.url) = 'https://github.com/' || lower(new.repo) || '/issues/' || new.number
      and exists (
        select from events e
        where e.issue_key = l.issue_key and e.type = 'issue.created'
          and coalesce(old.facts_at > e.created_at, false) is distinct from coalesce(new.facts_at > e.created_at, false))
    order by l.issue_key;
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_pull_request_heads_read() from public;

-- A merge window read that changes which default branch a task reads for the repository
-- (verification_chosen_default_branch, with the cached branch) marks each issue with an open pull
-- request of the repository. A move of the window's own branch, base or repository is the earlier
-- window trigger's (20270102060006).
create function verification_owe_on_merge_window_read() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  cached_read_at timestamptz;
  cached_branch text;
begin
  select b.read_at, b.default_branch into cached_read_at, cached_branch
    from repository_default_branches b where b.repo = lower(new.repo);
  if verification_chosen_default_branch(old.read_at, old.default_branch, cached_read_at, cached_branch)
     is distinct from
     verification_chosen_default_branch(new.read_at, new.default_branch, cached_read_at, cached_branch) then
    perform verification_owe_repository(new.repo);
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_merge_window_read() from public;

-- A cached default branch that comes, goes or is read again marks each issue with an open pull
-- request of the repository where it changes which default branch a task reads
-- (verification_chosen_default_branch, with the merge window's row), and both repositories where
-- its repository moves.
create function verification_owe_on_repository_default_branches() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  repo_of text;
  window_read_at timestamptz;
  window_branch text;
  before_branch text;
  after_branch text;
begin
  if tg_op = 'UPDATE' and old.repo is distinct from new.repo then
    perform verification_owe_repository(old.repo);
    perform verification_owe_repository(new.repo);
    return null;
  end if;
  if tg_op = 'DELETE' then
    repo_of := old.repo;
  else
    repo_of := new.repo;
  end if;
  select r.read_at, r.default_branch into window_read_at, window_branch
    from merge_window_repositories r where r.repo = lower(repo_of);
  if tg_op = 'INSERT' then
    before_branch := verification_chosen_default_branch(window_read_at, window_branch, null, null);
  else
    before_branch := verification_chosen_default_branch(window_read_at, window_branch, old.read_at, old.default_branch);
  end if;
  if tg_op = 'DELETE' then
    after_branch := verification_chosen_default_branch(window_read_at, window_branch, null, null);
  else
    after_branch := verification_chosen_default_branch(window_read_at, window_branch, new.read_at, new.default_branch);
  end if;
  if before_branch is distinct from after_branch then
    perform verification_owe_repository(repo_of);
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_repository_default_branches() from public;

-- A pull request's former head that comes, goes or moves marks the issue that owns the pull request
-- and the issue of each open pull request at its head, before and after: the CI fallback reads the
-- former heads and their times (core.CheckStateSubjects).
create function verification_owe_on_pull_request_former_heads() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    perform verification_owe(verification_pr_issue(old.repo, old.number));
    perform verification_owe_pull_request(old.repo, old.number);
  end if;
  if tg_op = 'INSERT' or tg_op = 'UPDATE' and (lower(old.repo), old.number) is distinct from (lower(new.repo), new.number) then
    perform verification_owe(verification_pr_issue(new.repo, new.number));
    perform verification_owe_pull_request(new.repo, new.number);
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_pull_request_former_heads() from public;

-- An issue event that its trigger chooses marks its issue: an issue.updated event that records a
-- verified opening reference (workflowstore.ReadOpeningGitHubReference).
create function verification_owe_on_issue_event() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform verification_owe(new.issue_key);
  return null;
end
$$;
revoke all on function verification_owe_on_issue_event() from public;
