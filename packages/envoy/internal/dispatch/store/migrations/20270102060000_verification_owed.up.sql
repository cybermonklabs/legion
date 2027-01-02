-- 20270102060000_verification_owed.up.sql: the Dispatch verification writer's owed marks, the scope
-- it last prepared them for, its stored decisions, the functions that mark an issue owed, and the
-- one answer of whether the writer's check run stands at a head.
--
-- verification_owed holds one row for each issue whose open pull requests the writer owes a
-- decision. Input writes append to verification_owed_pending without taking the issue mark's row
-- lock. At commit the deferred trigger drains the transaction's keys in issue order and advances
-- each issue's generation once, due at once with no failure. A writer settles a mark only when
-- both its id and its generation still match the row it read. A new row starts at generation 1,
-- and its id distinguishes it from the row it replaces. No foreign key takes a lock on the issue.
-- The triggers on the input tables come later, one migration per table, since each takes the
-- table's SHARE ROW EXCLUSIVE lock.
--
-- verification_writer_scope records the App, repositories and origin that the writer last
-- prepared the marks for. When scope changes, the writer marks every open pull request of its
-- repositories in the transaction that records the new scope.
--
-- verification_decisions keeps every decision the writer stored, each with its revision. A stored
-- decision is never changed or removed: the check run, the route and the command name it by that
-- revision.
--
-- Locks. This file makes new tables and functions alone and locks no table that stands before it.
-- The functions read the input tables when they run, not here.
--
-- The way back is an image rollback alone: the release before writes none of this. The down file
-- drops it all, after the trigger migrations' down files.
create table verification_owed (
    id bigint generated always as identity primary key,
    issue_key text not null unique,
    gen bigint not null default 1,
    xact_id xid8 not null default pg_current_xact_id(),
    due_at timestamptz not null default now(),
    -- failures counts the writer's failed rounds of the mark, a small number.
    -- squawk-ignore prefer-bigint-over-int
    failures integer not null default 0 check (failures >= 0)
);
create index verification_owed_due on verification_owed (due_at, id);

create table verification_owed_heads (
    id bigint generated always as identity primary key,
    repo text not null,
    head_sha text not null,
    gen bigint not null default 1,
    xact_id xid8 not null default pg_current_xact_id(),
    due_at timestamptz not null default now(),
    -- squawk-ignore prefer-bigint-over-int
    failures integer not null default 0 check (failures >= 0),
    unique (repo, head_sha)
);
create index verification_owed_heads_due on verification_owed_heads (due_at, id);

create table verification_owed_pending (
    xact_id xid8 not null default pg_current_xact_id(),
    issue_key text,
    repo text,
    head_sha text,
    check ((issue_key is not null and repo is null and head_sha is null)
        or (issue_key is null and repo is not null and head_sha is not null))
);
create index verification_owed_pending_xact on verification_owed_pending (xact_id);

create table verification_writer_scope (
    id boolean primary key default true check (id),
    app_id bigint not null,
    repos text[] not null,
    origin text not null default '',
    prepared_at timestamptz not null default now()
);

create table verification_decisions (
    revision bigint generated always as identity primary key,
    repo text not null,
    -- number stays integer: it is a pull request number, which Dispatch stores as integer.
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    head_sha text not null,
    issue_key text not null,
    pass boolean not null,
    legion_pr boolean not null,
    counted jsonb not null,
    missing jsonb not null,
    decided_at timestamptz not null default now(),
    -- The route reads counted and missing as JSON arrays of items, and a decision passes when
    -- nothing is missing. A stored decision is never changed, so a row that broke either rule would
    -- answer every read of its revision wrongly or not at all.
    constraint verification_decisions_counted_array check (jsonb_typeof(counted) = 'array'),
    constraint verification_decisions_missing_array check (jsonb_typeof(missing) = 'array'),
    constraint verification_decisions_pass_when_nothing_missing check (pass = (missing = '[]'::jsonb))
);
create index verification_decisions_pull_head_issue on verification_decisions (lower(repo), number, head_sha, issue_key, revision desc);
create index verification_decisions_pull on verification_decisions (lower(repo), number, revision desc);
create index verification_decisions_head on verification_decisions (lower(repo), head_sha, revision desc);

-- The read login gets column-level access to every column of these tables.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (id, issue_key, gen, xact_id, due_at, failures) on verification_owed to dispatch_reader;
    grant select (id, repo, head_sha, gen, xact_id, due_at, failures) on verification_owed_heads to dispatch_reader;
    grant select (xact_id, issue_key, repo, head_sha) on verification_owed_pending to dispatch_reader;
    grant select (id, app_id, repos, origin, prepared_at) on verification_writer_scope to dispatch_reader;
    grant select (revision, repo, number, head_sha, issue_key, pass, legion_pr, counted, missing, decided_at)
      on verification_decisions to dispatch_reader;
  end if;
end
$$;

-- A stored decision stands as it was written.
create function verification_decisions_append_only() returns trigger
language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
  raise exception using
    errcode = 'object_not_in_prerequisite_state',
    message = format('a stored decision stands as it was written: %s of verification_decisions is refused', lower(tg_op)),
    hint = 'the writer stores a changed decision as a new revision';
end
$$;
revoke all on function verification_decisions_append_only() from public;

create trigger verification_decisions_append_only
  before update or delete on verification_decisions
  for each row execute function verification_decisions_append_only();

-- verification_owe queues a mark without locking the issue's standing mark. A null or empty key
-- queues nothing.
create function verification_owe(p_issue text) returns void language plpgsql as $$
begin
  if p_issue is null or p_issue = '' then
    return;
  end if;
  insert into verification_owed_pending (issue_key) values (p_issue);
end $$;

create function verification_owe_keys(p_keys text[]) returns setof text
language sql stable as $$
  select distinct issue_key from unnest(p_keys) pending(issue_key) where issue_key <> ''
$$;

create function verification_flush_owed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  issue_keys text[];
  repos text[];
  heads text[];
  issues_advanced boolean;
begin
  with pending as (
    delete from verification_owed_pending where xact_id = new.xact_id returning issue_key, repo, head_sha
  )
  select array_agg(issue_key) filter (where issue_key is not null),
         array_agg(repo order by repo, head_sha) filter (where repo is not null),
         array_agg(head_sha order by repo, head_sha) filter (where repo is not null)
  into issue_keys, repos, heads from pending;
  insert into verification_owed as owed (issue_key, xact_id)
  select issue_key, new.xact_id
  from verification_owe_keys(issue_keys) keys(issue_key)
  order by issue_key collate "C"
  on conflict (issue_key) do update set gen = owed.gen + 1, due_at = now(), failures = 0,
    xact_id = excluded.xact_id
  where owed.xact_id is distinct from excluded.xact_id;
  issues_advanced := found;

  insert into verification_owed_heads as owed (repo, head_sha, xact_id)
  select repo, head_sha, new.xact_id
  from (select distinct repo, head_sha from unnest(repos, heads) h(repo, head_sha)) keys
  order by repo collate "C", head_sha collate "C"
  on conflict (repo, head_sha) do update set gen = owed.gen + 1, due_at = now(), failures = 0,
    xact_id = excluded.xact_id
  where owed.xact_id is distinct from excluded.xact_id;
  if issues_advanced or found then
    perform pg_notify('dispatch_verification_owed', '');
  end if;
  return null;
end $$;
revoke all on function verification_flush_owed() from public;

create constraint trigger verification_flush_owed after insert on verification_owed_pending
  deferrable initially deferred for each row execute function verification_flush_owed();

-- verification_owe_head marks the issue of each open pull request of a repository at one head. The
-- run at a head is decided by every pull request that decides there, so a change of which pull
-- requests decide at a head (one opens, closes, moves, changes issue, or its head repository moves)
-- owes each of them, whichever issue owns it: a pull request that left the head is no longer a head
-- of its issue, and its issue's mark alone would not reach the head.
-- It also marks a published head or one with a write in flight if a pull request remains open.
create function verification_owe_head(p_repo text, p_head text) returns void language plpgsql as $$
begin
  if p_repo is null or coalesce(p_head, '') = '' then
    return;
  end if;
  perform verification_owe(at_head.issue_key)
  from (select distinct verification_pr_issue(h.repo, h.number) as issue_key
        from pull_request_heads h
        where h.state = 'open' and lower(h.repo) = lower(p_repo) and h.head_sha = p_head) at_head;
  insert into verification_owed_pending (repo, head_sha)
  select lower(p_repo), p_head
  where exists (select from pull_request_heads h where lower(h.repo) = lower(p_repo) and h.head_sha = p_head and h.state = 'open')
    and (exists (select from check_run_verdicts v
           where v.repo = lower(p_repo) and v.head_sha = p_head and v.check_name = 'Dispatch verification')
      or exists (select from check_run_post_attempts a
           where a.repo = lower(p_repo) and a.head_sha = p_head and a.check_name = 'Dispatch verification' and a.unresolved));
end $$;

-- verification_owe_pull_request marks the issue of each open pull request at the head of a pull
-- request whose head row is open, its own included: a fact of one pull request can change which
-- pull requests decide at its head.
create function verification_owe_pull_request(p_repo text, p_number integer) returns void language plpgsql as $$
begin
  perform verification_owe_head(h.repo, h.head_sha)
  from pull_request_heads h
  where lower(h.repo) = lower(p_repo) and h.number = p_number and h.state = 'open';
end $$;

-- verification_owe_stacked marks the issue of each open pull request of a repository whose base
-- branch is p_branch: the pull requests stacked on the pull request whose head branch it is, or on
-- that branch's pushed tip.
create function verification_owe_stacked(p_repo text, p_branch text) returns void language plpgsql as $$
begin
  if p_repo is null or coalesce(p_branch, '') = '' then
    return;
  end if;
  perform verification_owe(stacked.issue_key)
  from (select distinct verification_pr_issue(h.repo, h.number) as issue_key
        from pull_request_heads h
        where h.state = 'open' and lower(h.repo) = lower(p_repo) and h.base_ref = p_branch) stacked;
end $$;

-- verification_owe_repository marks the issue of each open pull request of a repository.
create function verification_owe_repository(p_repo text) returns void language plpgsql as $$
begin
  if p_repo is null then
    return;
  end if;
  perform verification_owe(held.issue_key)
  from (select distinct verification_pr_issue(h.repo, h.number) as issue_key
        from pull_request_heads h
        where h.state = 'open' and lower(h.repo) = lower(p_repo)) held;
end $$;

-- verification_window_in_repo is the merge window's arm of pull_request_head_in_repo (migration
-- 20261222072730): whether the window's facts read the head of p_repo's pull request p_number in
-- the repository itself, null where no fact knows. The stored facts row of (p_skip_repo, p_number)
-- is left out, and a row of (p_row_repo, p_number) whose cross_repository is p_row_cross is read in
-- its place, so a trigger can ask what the rule answered before its row changed.
create function verification_window_in_repo(p_repo text, p_number integer, p_skip_repo text,
    p_row_repo text, p_row_cross boolean) returns boolean language sql stable as $$
  select not known.cross_repository
  from (
    select w.repo, f.cross_repository
    from merge_window_repositories w
    join pull_request_window_facts f on f.repo = w.repo and f.number = p_number
    where lower(w.repo) = lower(p_repo) and f.cross_repository is not null
      and f.repo is distinct from p_skip_repo
    union all
    select w.repo, p_row_cross
    from merge_window_repositories w
    where w.repo = p_row_repo and lower(w.repo) = lower(p_repo) and p_row_cross is not null
  ) known
  order by (known.repo = p_repo) desc, known.repo collate "C"
  limit 1
$$;

-- verification_repository_proof is the repository proof of a pull request's head as the task
-- workflow reads it (workflowstore's taskPullRepositoryProof), from the head row's own fields and
-- the claim's and window's answers at that head: true where the head is in the repository, false
-- where it is in a fork, null where nothing proves it (unread).
create function verification_repository_proof(p_repo text, p_head_sha text, p_event_at timestamptz,
    p_checked_at timestamptz, p_verified_repository text, p_verified_head_sha text,
    p_verified_event_at timestamptz, p_claim boolean, p_cross boolean) returns boolean
language sql immutable as $$
  select case
    when p_verified_head_sha = p_head_sha and p_verified_event_at = p_event_at
      then lower(p_verified_repository) = lower(p_repo)
    when p_checked_at is not null then coalesce(p_claim, not p_cross)
  end
$$;

-- verification_proof_claim is the claim's answer that the repository proof reads: the merge bot's
-- claim at the head row's head and event time.
create function verification_proof_claim(p_repo text, p_number integer, p_head_sha text,
    p_event_at timestamptz) returns boolean language sql stable as $$
  select c.head_in_repo from merge_bot_pull_request_claims c
  where c.repo = p_repo and c.number = p_number and c.head_sha = p_head_sha
    and c.updated_at is not distinct from p_event_at
$$;

-- verification_proof_cross is the window's cross_repository that the repository proof reads, at the
-- head row's head and event time. As verification_window_in_repo, it leaves out the stored row of
-- (p_skip_repo, p_number) and reads the row of (p_row_repo, p_number) in its place, with its head,
-- event time and cross_repository.
create function verification_proof_cross(p_repo text, p_number integer, p_head_sha text,
    p_event_at timestamptz, p_skip_repo text, p_row_repo text, p_row_head_sha text,
    p_row_event_at timestamptz, p_row_cross boolean) returns boolean language sql stable as $$
  select known.cross_repository
  from (
    select f.repo, f.cross_repository
    from pull_request_window_facts f
    where lower(f.repo) = lower(p_repo) and f.number = p_number and f.head_sha = p_head_sha
      and f.event_at is not distinct from p_event_at and f.repo is distinct from p_skip_repo
    union all
    select p_row_repo, p_row_cross
    where lower(p_row_repo) = lower(p_repo) and p_row_head_sha = p_head_sha
      and p_row_event_at is not distinct from p_event_at
  ) known
  order by (known.repo = p_repo) desc, known.repo collate "C"
  limit 1
$$;

-- The trigger functions. Each runs as its owner, so a caller whose reads a policy limits still
-- marks every issue that its write moves, and none is open to PUBLIC.

-- A check state or a set of check states marks its issue, before and after.
create function verification_owe_on_check_states() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    perform verification_owe(old.issue_key);
  end if;
  if tg_op = 'INSERT' or tg_op = 'UPDATE' and new.issue_key is distinct from old.issue_key then
    perform verification_owe(new.issue_key);
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_check_states() from public;

create function verification_owe_on_check_state_sets() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    perform verification_owe(old.issue_key);
  end if;
  if tg_op = 'INSERT' or tg_op = 'UPDATE' and new.issue_key is distinct from old.issue_key then
    perform verification_owe(new.issue_key);
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_check_state_sets() from public;

-- A workflow node marks the issue it names. Its triggers choose the kinds that a decision reads.
create function verification_owe_on_workflow_nodes() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    perform verification_owe(old.attributes ->> 'issue');
  end if;
  if tg_op = 'INSERT' or tg_op = 'UPDATE' and (new.attributes ->> 'issue') is distinct from (old.attributes ->> 'issue') then
    perform verification_owe(new.attributes ->> 'issue');
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_workflow_nodes() from public;

-- A design-gate publication marks its issue.
create function verification_owe_on_design_gate_publications() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    perform verification_owe(old.issue);
  end if;
  if tg_op = 'INSERT' or tg_op = 'UPDATE' and new.issue is distinct from old.issue then
    perform verification_owe(new.issue);
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_design_gate_publications() from public;

-- A pull request head change marks the issues that hold the pull request before and after, as
-- well as the issues of its head's other open pull requests. A change of its head, branch, state
-- or repository proof also marks the pull requests stacked on its head branch.
create function verification_owe_on_pull_request_heads() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  before_proof boolean;
  after_proof boolean;
  proof_moved boolean := false;
begin
  if tg_op = 'UPDATE' then
    before_proof := verification_repository_proof(old.repo, old.head_sha, old.event_at, old.checked_at,
      old.verified_head_repository, old.verified_repository_head_sha, old.verified_repository_event_at,
      verification_proof_claim(old.repo, old.number, old.head_sha, old.event_at),
      verification_proof_cross(old.repo, old.number, old.head_sha, old.event_at, null, null, null, null, null));
    after_proof := verification_repository_proof(new.repo, new.head_sha, new.event_at, new.checked_at,
      new.verified_head_repository, new.verified_repository_head_sha, new.verified_repository_event_at,
      verification_proof_claim(new.repo, new.number, new.head_sha, new.event_at),
      verification_proof_cross(new.repo, new.number, new.head_sha, new.event_at, null, null, null, null, null));
    proof_moved := before_proof is distinct from after_proof;
  end if;
  if tg_op <> 'UPDATE' or proof_moved
     or (old.repo, old.number, old.head_sha, old.base_ref, old.state, old.issue_key, old.head_ref, old.read_via)
        is distinct from (new.repo, new.number, new.head_sha, new.base_ref, new.state, new.issue_key, new.head_ref, new.read_via) then
    if tg_op <> 'INSERT' then
      if old.issue_key is not null then
        perform verification_owe(old.issue_key);
      elsif old.read_via is null then
        perform verification_owe((select min(holder)
          from check_states_link_holders(array[lower(old.repo)], old.number) holder));
      end if;
      perform verification_owe_head(old.repo, old.head_sha);
    end if;
    if tg_op <> 'DELETE' then
      perform verification_owe(verification_pr_issue(new.repo, new.number));
      perform verification_owe_head(new.repo, new.head_sha);
    end if;
  end if;
  if tg_op <> 'UPDATE' or proof_moved
     or (old.repo, old.number, old.head_sha, old.head_ref, old.state)
        is distinct from (new.repo, new.number, new.head_sha, new.head_ref, new.state) then
    if tg_op <> 'INSERT' then
      perform verification_owe_stacked(old.repo, old.head_ref);
    end if;
    if tg_op <> 'DELETE' and (tg_op = 'INSERT' or (old.repo, old.head_ref) is distinct from (new.repo, new.head_ref)) then
      perform verification_owe_stacked(new.repo, new.head_ref);
    end if;
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_pull_request_heads() from public;

-- The merge window's repository row marks each issue with an open pull request of the repository
-- where the row comes or goes, or its base commit or default branch moves.
create function verification_owe_on_merge_window_repositories() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    perform verification_owe_repository(old.repo);
  end if;
  if tg_op = 'INSERT' or tg_op = 'UPDATE' and lower(new.repo) is distinct from lower(old.repo) then
    perform verification_owe_repository(new.repo);
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_merge_window_repositories() from public;

-- A merge-bot claim marks its pull request's issue where pull_request_head_in_repo answers otherwise
-- after the write than the same rule answers over the claim before it, with the head unchanged. It
-- also marks the pull requests stacked on the claimed pull request's head branch where the
-- repository proof of its head changes.
create function verification_owe_on_merge_bot_pull_request_claims() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  claim record;
  head record;
  window_answer boolean;
  before_answer boolean;
  cross_answer boolean;
begin
  if tg_op = 'UPDATE' and (old.repo, old.number) is distinct from (new.repo, new.number) then
    perform verification_owe_pull_request(old.repo, old.number);
    perform verification_owe_pull_request(new.repo, new.number);
    return null;
  end if;
  if tg_op = 'DELETE' then
    claim := old;
  else
    claim := new;
  end if;
  window_answer := verification_window_in_repo(claim.repo, claim.number, null, null, null);
  if tg_op = 'INSERT' then
    before_answer := coalesce(window_answer, true);
  else
    before_answer := old.head_in_repo;
  end if;
  if before_answer is distinct from pull_request_head_in_repo(claim.repo, claim.number) then
    perform verification_owe_pull_request(claim.repo, claim.number);
  end if;
  select h.repo, h.head_sha, h.head_ref, h.event_at, h.checked_at, h.verified_head_repository,
         h.verified_repository_head_sha, h.verified_repository_event_at
    into head
    from pull_request_heads h where h.repo = claim.repo and h.number = claim.number;
  if found then
    cross_answer := verification_proof_cross(head.repo, claim.number, head.head_sha, head.event_at, null, null, null, null, null);
    if verification_repository_proof(head.repo, head.head_sha, head.event_at, head.checked_at,
         head.verified_head_repository, head.verified_repository_head_sha, head.verified_repository_event_at,
         case when tg_op <> 'INSERT' and old.head_sha = head.head_sha and old.updated_at is not distinct from head.event_at
              then old.head_in_repo end,
         cross_answer)
       is distinct from
       verification_repository_proof(head.repo, head.head_sha, head.event_at, head.checked_at,
         head.verified_head_repository, head.verified_repository_head_sha, head.verified_repository_event_at,
         verification_proof_claim(head.repo, claim.number, head.head_sha, head.event_at),
         cross_answer) then
      perform verification_owe_pull_request(head.repo, claim.number);
      perform verification_owe_stacked(head.repo, head.head_ref);
    end if;
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_merge_bot_pull_request_claims() from public;

-- The merge window's facts of a pull request mark its issue where pull_request_head_in_repo answers
-- otherwise after the write than the same rule answers over the facts before it, with the head
-- unchanged. They also mark the pull requests stacked on its head branch where the repository proof
-- of its head changes.
create function verification_owe_on_pull_request_window_facts() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  head record;
  number_of integer;
  repo_of text;
  stored_claim boolean;
  before_answer boolean;
  claim_answer boolean;
begin
  if tg_op = 'DELETE' then
    repo_of := old.repo;
    number_of := old.number;
  else
    repo_of := new.repo;
    number_of := new.number;
  end if;
  if tg_op = 'UPDATE' and (lower(old.repo), old.number) is distinct from (lower(new.repo), new.number) then
    perform verification_owe_pull_request(old.repo, old.number);
    perform verification_owe_pull_request(new.repo, new.number);
    return null;
  end if;
  select h.repo, h.head_sha, h.head_ref, h.event_at, h.checked_at, h.verified_head_repository,
         h.verified_repository_head_sha, h.verified_repository_event_at
    into head
    from pull_request_heads h where lower(h.repo) = lower(repo_of) and h.number = number_of;
  if not found then
    return null;
  end if;
  select c.head_in_repo into stored_claim
    from merge_bot_pull_request_claims c where c.repo = head.repo and c.number = number_of;
  before_answer := coalesce(stored_claim,
    verification_window_in_repo(head.repo, number_of, new.repo, old.repo, old.cross_repository), true);
  if before_answer is distinct from pull_request_head_in_repo(head.repo, number_of) then
    perform verification_owe_pull_request(head.repo, number_of);
  end if;
  claim_answer := verification_proof_claim(head.repo, number_of, head.head_sha, head.event_at);
  if verification_repository_proof(head.repo, head.head_sha, head.event_at, head.checked_at,
       head.verified_head_repository, head.verified_repository_head_sha, head.verified_repository_event_at,
       claim_answer,
       verification_proof_cross(head.repo, number_of, head.head_sha, head.event_at,
         new.repo, old.repo, old.head_sha, old.event_at, old.cross_repository))
     is distinct from
     verification_repository_proof(head.repo, head.head_sha, head.event_at, head.checked_at,
       head.verified_head_repository, head.verified_repository_head_sha, head.verified_repository_event_at,
       claim_answer,
       verification_proof_cross(head.repo, number_of, head.head_sha, head.event_at, null, null, null, null, null)) then
    perform verification_owe_pull_request(head.repo, number_of);
    perform verification_owe_stacked(head.repo, head.head_ref);
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_pull_request_window_facts() from public;

-- A branch's newest pushed tip marks the pull requests whose base is that branch, where it comes,
-- moves or goes.
create function verification_owe_on_workflow_task_readiness_base_tips() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    perform verification_owe_stacked(old.repo, old.base_ref);
  end if;
  if tg_op = 'INSERT' or tg_op = 'UPDATE' and (old.repo, old.base_ref) is distinct from (new.repo, new.base_ref) then
    perform verification_owe_stacked(new.repo, new.base_ref);
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_workflow_task_readiness_base_tips() from public;

-- An issue link that names a pull request (/pull/<n>) or an imported issue (/issues/<n>) marks the
-- link's issue and the issue that owns the pull request of that number.
create function verification_owe_on_issue_external_links() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  named constant text := '^https://github\.com/([a-z0-9][a-z0-9_-]{0,38}/[a-z0-9._-]+)/(pull|issues)/([1-9][0-9]{0,8})$';
  parts text[];
begin
  if tg_op <> 'INSERT' then
    parts := regexp_match(lower(old.url), named);
    if parts is not null then
      perform verification_owe(old.issue_key);
      perform verification_owe_pull_request(parts[1], parts[3]::integer);
    end if;
  end if;
  if tg_op <> 'DELETE' then
    parts := regexp_match(lower(new.url), named);
    if parts is not null then
      perform verification_owe(new.issue_key);
      perform verification_owe_pull_request(parts[1], parts[3]::integer);
    end if;
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_issue_external_links() from public;

-- A test report's event marks its issue: the report changed the issue's declarations or evidence
-- at an open pull request's head, which no check state's label may show.
create function verification_owe_test_report() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform verification_owe(new.issue_key);
  return null;
end
$$;
revoke all on function verification_owe_test_report() from public;

-- The task workflow's reports, launches, task slots and pull request bindings mark their issue,
-- before and after, as they move the delivery ranks (delivery_rank_queue_inputs, migration
-- 20261227025657): a decision under a task plan reads them.
create function verification_owe_on_workflow_run_reports() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    perform verification_owe(old.issue_key);
  end if;
  if tg_op = 'INSERT' or tg_op = 'UPDATE' and new.issue_key is distinct from old.issue_key then
    perform verification_owe(new.issue_key);
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_workflow_run_reports() from public;

create function verification_owe_on_workflow_run_launches() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    perform verification_owe(old.issue_key);
  end if;
  if tg_op = 'INSERT' or tg_op = 'UPDATE' and new.issue_key is distinct from old.issue_key then
    perform verification_owe(new.issue_key);
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_workflow_run_launches() from public;

create function verification_owe_on_workflow_task_slots() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    perform verification_owe(old.issue_key);
  end if;
  if tg_op = 'INSERT' or tg_op = 'UPDATE' and new.issue_key is distinct from old.issue_key then
    perform verification_owe(new.issue_key);
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_workflow_task_slots() from public;

-- A binding also marks the issue that owns the bound pull request.
create function verification_owe_on_workflow_task_pull_requests() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    perform verification_owe(old.issue_key);
    perform verification_owe_pull_request(old.repo, old.number);
  end if;
  if tg_op <> 'DELETE' then
    perform verification_owe(new.issue_key);
    perform verification_owe_pull_request(new.repo, new.number);
  end if;
  return null;
end
$$;
revoke all on function verification_owe_on_workflow_task_pull_requests() from public;

-- verification_published answers the confirmed Dispatch verification check run at a head: its run
-- id, conclusion, the revision of the decision it posted, its GitHub App and when it was posted.
-- posted is true only where the run is of the GitHub App that the writer's recorded scope names, the
-- repository is in that scope, the head is not owed, and no current owner of an open pull request
-- there holds an owed mark. For a success, a mark of a former owner whose decision contributed to
-- the run also makes it owed. No row where no confirmed run stands at the canonical repository key.
create function verification_published(p_repo text, p_head text)
returns table (check_run_id bigint, conclusion text, revision bigint, app_id bigint, completed_at timestamptz, posted boolean)
language sql stable as $$
  select v.check_run_id, v.conclusion, v.decision_revision, v.app_id, v.posted_at,
         exists (
           select from verification_writer_scope s
           where s.app_id = v.app_id and lower(p_repo) = any(s.repos))
         and not exists (select from verification_owed_heads h where h.repo = v.repo and h.head_sha = v.head_sha)
         and not exists (
           select from pull_request_heads h
           join verification_owed o on o.issue_key = verification_pr_issue(h.repo, h.number)
           where lower(h.repo) = lower(p_repo) and h.head_sha = p_head and h.state = 'open')
         and (v.conclusion <> 'success' or not exists (
           select from pull_request_heads h
           join lateral (
             select d.issue_key from verification_decisions d
             where lower(d.repo) = v.repo and d.number = h.number and d.head_sha = v.head_sha
               and d.revision <= v.decision_revision
             order by d.revision desc limit 1
           ) decided on true
           join verification_owed o on o.issue_key = decided.issue_key
           where lower(h.repo) = v.repo and h.head_sha = v.head_sha and h.state = 'open'
             and (pull_request_head_in_repo(h.repo, h.number) or not exists (
               select from pull_request_heads own
               where lower(own.repo) = v.repo and own.head_sha = v.head_sha and own.state = 'open'
                 and pull_request_head_in_repo(own.repo, own.number)))))
  from check_run_verdicts v
  where v.repo = lower(p_repo) and v.head_sha = p_head and v.check_name = 'Dispatch verification' and v.confirmed
$$;
