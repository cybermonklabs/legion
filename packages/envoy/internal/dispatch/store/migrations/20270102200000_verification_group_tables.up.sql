-- 20270102200000_verification_group_tables.up.sql: the tables of the verification writer's merge
-- group commits.
--
-- On a repository that keeps GitHub's merge queue, the verification writer writes Dispatch
-- verification on each live merge group commit that the merge window records in
-- merge_window_merge_groups. verification_group_members binds a group, once, to the pull requests
-- that the first read of the merge queue listing the group put at or before its last entry, each at
-- the head that read listed: the commits the group merges. verification_owed_groups marks each group
-- whose decision the writer owes. Each mark is a row of its own with a new number from a sequence,
-- so a transaction that marks a group inserts and never waits for another one's mark; the writer
-- reads a group's newest number and ends only the rows up to it. verification_group_decisions keeps
-- each decision the writer made for a group, and a write of the group's check names its revision.
-- verification_owed_group_binds marks each repository whose stored rows can bind a group now: the
-- writer binds it from the stored queue read. The triggers that mark a group or a repository come
-- in the next migrations, one for each table they watch.
--
-- A binding reads a stored queue read, the groups the window records and the heads Dispatch stores,
-- and each of those comes in its own transaction. So only the writer binds, and no trigger does: a
-- write that can make a group bindable leaves a mark in its own transaction, the group's mark where
-- it records the group and a repository's mark where it stores a queue read or a head, whatever
-- groups that transaction can see. The writer reads its marks, then binds each repository it read
-- a mark of under a lock per repository, in a statement after it takes the lock, and then decides.
-- So the binding reads the rows of each write whose mark the writer read, and of every write that
-- committed before. A trigger only inserts rows, so it waits for no lock and no other transaction,
-- and it fires with its statement, so a transaction that writes one of these tables can alter it.
--
-- Locks: it creates relations and functions and locks no existing relation.
-- The way back is an image rollback alone: the release before reads none of these tables.

create sequence public.verification_owed_groups_marks;

create table public.verification_owed_groups (
  mark bigint primary key default nextval('public.verification_owed_groups_marks'),
  repo text not null,
  head_sha text not null,
  due_at timestamptz not null default now(),
  -- failures counts the writer's failed rounds of the mark, a small number.
  -- squawk-ignore prefer-bigint-over-int
  failures integer not null default 0 check (failures >= 0)
);
create index verification_owed_groups_group on public.verification_owed_groups (repo, head_sha, mark);
create index verification_owed_groups_due on public.verification_owed_groups (due_at);

create table public.verification_owed_group_binds (
  mark bigint primary key default nextval('public.verification_owed_groups_marks'),
  repo text not null,
  due_at timestamptz not null default now()
);
create index verification_owed_group_binds_repo on public.verification_owed_group_binds (repo, mark);

create table public.verification_group_members (
  repo text not null,
  head_sha text not null,
  -- number stays integer: it is a pull request number, which Dispatch stores as integer.
  -- squawk-ignore prefer-bigint-over-int
  number integer not null,
  member_head text not null,
  -- position is the member's place in the queue read that bound the group, a small number.
  -- squawk-ignore prefer-bigint-over-int
  position integer not null,
  bound_at timestamptz not null default now(),
  primary key (repo, head_sha, number)
);
create index verification_group_members_pull on public.verification_group_members (lower(repo), number);
create index verification_group_members_member_head on public.verification_group_members (lower(repo), member_head);

create table public.verification_group_decisions (
  revision bigint generated always as identity primary key,
  repo text not null,
  head_sha text not null,
  pass boolean not null,
  members jsonb not null,
  missing jsonb not null,
  decided_at timestamptz not null default now()
);
create index verification_group_decisions_group on public.verification_group_decisions (repo, head_sha, revision desc);

-- The read role reads every column of the four tables: none holds a credential.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (repo, head_sha, mark, due_at, failures) on public.verification_owed_groups to dispatch_reader;
    grant select (mark, repo, due_at) on public.verification_owed_group_binds to dispatch_reader;
    grant select (repo, head_sha, number, member_head, position, bound_at)
      on public.verification_group_members to dispatch_reader;
    grant select (revision, repo, head_sha, pass, members, missing, decided_at)
      on public.verification_group_decisions to dispatch_reader;
  end if;
end
$$;

-- verification_owe_group adds a mark for each live group of p_repo whose commit is in p_heads, or
-- for each live group of p_repo where p_heads is null, and wakes the writer. It numbers the marks in
-- commit order. A new mark is due now with no failures, whatever the group's earlier marks hold.
create function public.verification_owe_group(p_repo text, p_heads text[]) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into public.verification_owed_groups (repo, head_sha)
  select g.repo, g.head_sha from public.merge_window_merge_groups g
   where g.repo = p_repo and g.destroyed_at is null and (p_heads is null or g.head_sha = any(p_heads))
   order by g.head_sha collate "C";
  if found then
    perform pg_notify('dispatch_verification_owed', '');
  end if;
end
$$;
revoke all on function public.verification_owe_group(text, text[]) from public;

-- verification_owe_group_bind marks p_repo for the writer to bind from its stored queue read, and
-- wakes the writer. The mark names no group, so it holds for a group that its transaction cannot
-- see yet.
create function public.verification_owe_group_bind(p_repo text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  insert into public.verification_owed_group_binds (repo) values (p_repo);
  perform pg_notify('dispatch_verification_owed', '');
end
$$;
revoke all on function public.verification_owe_group_bind(text) from public;

-- verification_bind_groups binds each live group of p_repo that p_entries, a read of its merge queue
-- (merge_window_queues.entries), lists and that no read bound before, and marks each group it binds.
-- Queue order is GitHub's position where every entry of the read has one, else the order of the
-- array, which is the order the read listed. A group's members are the entries up to its last entry
-- in that order, at the heads this read lists. A group stays unbound while an entry up to its last
-- one names no pull request or head, or names a head other than the one Dispatch stores for that
-- pull request: a read can list a pushed pull request's new head before GitHub drops it from the
-- queue, and the group commit merges the old one. A later read, or Dispatch storing the listed head,
-- binds it. Its caller holds the repository's binding lock (verification_bind_stored_groups).
create function public.verification_bind_groups(p_repo text, p_entries jsonb) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  bound_heads text[];
begin
  if p_entries is null or jsonb_typeof(p_entries) <> 'array' then
    return;
  end if;
  with entries_read as (
    select e.entry, e.ord, nullif(coalesce((e.entry->>'position')::integer, 0), 0) as place
      from jsonb_array_elements(p_entries) with ordinality as e(entry, ord)
  ), placed as (
    select not exists (select from entries_read r where r.place is null) as every_place
  ), listed as (
    select coalesce(r.entry->>'group', '') as group_sha,
           coalesce((r.entry->>'number')::integer, 0) as number,
           coalesce(r.entry->>'head', '') as head,
           (row_number() over (order by case when p.every_place then r.place end, r.ord))::integer as ord
      from entries_read r cross join placed p
  ), ends as (
    select l.group_sha, max(l.ord) as last from listed l where l.group_sha <> '' group by l.group_sha
  ), bindable as (
    select ends.group_sha, ends.last from ends
      join public.merge_window_merge_groups g on g.repo = p_repo and g.head_sha = ends.group_sha and g.destroyed_at is null
     where not exists (select from public.verification_group_members b where b.repo = p_repo and b.head_sha = ends.group_sha)
       and not exists (select from listed m where m.ord <= ends.last and (m.number <= 0 or m.head = ''))
       and not exists (
         select from listed m join public.pull_request_heads h on lower(h.repo) = lower(p_repo) and h.number = m.number
          where m.ord <= ends.last and h.head_sha <> m.head)
  ), bound as (
    insert into public.verification_group_members (repo, head_sha, number, member_head, position)
    select p_repo, b.group_sha, m.number, m.head, m.ord from bindable b join listed m on m.ord <= b.last
    on conflict do nothing
    returning head_sha
  )
  select array_agg(distinct bound.head_sha) into bound_heads from bound;
  if bound_heads is not null then
    perform public.verification_owe_group(p_repo, bound_heads);
  end if;
end
$$;
revoke all on function public.verification_bind_groups(text, jsonb) from public;

-- verification_bind_stored_groups waits for p_repo's binding lock, which its transaction then holds
-- until it ends, and binds from the queue read the window stores for p_repo. It reads the stored
-- rows in a statement after the lock, so it reads what each transaction that committed before the
-- lock committed. Only the writer calls it.
create function public.verification_bind_stored_groups(p_repo text) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if p_repo is null then
    return;
  end if;
  perform pg_advisory_xact_lock(pg_catalog.hashtext('dispatch-verification-bind-groups'), pg_catalog.hashtext(lower(p_repo)));
  perform public.verification_bind_groups(q.repo, q.entries) from public.merge_window_queues q where lower(q.repo) = lower(p_repo);
end
$$;
revoke all on function public.verification_bind_stored_groups(text) from public;
