-- 20270102200000_verification_group_tables.up.sql: the tables of the verification writer's merge
-- group commits.
--
-- On a repository that keeps GitHub's merge queue, the verification writer writes Dispatch
-- verification on each live merge group commit that the merge window records in
-- merge_window_merge_groups. verification_group_members binds a group, once, to the pull requests
-- that the first read of the merge queue listing the group put at or before its last entry, each at
-- the head that read listed: the commits the group merges. verification_owed_groups marks each group
-- whose decision the writer owes; a new mark takes a new number from a sequence, so the writer ends
-- only the mark it read. verification_group_decisions keeps each decision the writer made for a
-- group, and a write of the group's check names its revision. The triggers that mark a group come in
-- the next migrations, one for each table they watch.
--
-- Locks: it creates relations and functions and locks no existing relation.
-- The way back is an image rollback alone: the release before reads none of these tables.

create sequence public.verification_owed_groups_marks;

create table public.verification_owed_groups (
  repo text not null,
  head_sha text not null,
  mark bigint not null default nextval('public.verification_owed_groups_marks'),
  due_at timestamptz not null default now(),
  failures integer not null default 0,
  primary key (repo, head_sha)
);
create index verification_owed_groups_due on public.verification_owed_groups (due_at);

create table public.verification_group_members (
  repo text not null,
  head_sha text not null,
  number integer not null,
  member_head text not null,
  position integer not null,
  bound_at timestamptz not null default now(),
  primary key (repo, head_sha, number)
);
create index verification_group_members_pull on public.verification_group_members (lower(repo), number);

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

-- verification_owe_group marks each live group of p_repo whose commit is in p_heads, or each live
-- group of p_repo where p_heads is null, and wakes the writer.
create function public.verification_owe_group(p_repo text, p_heads text[]) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  return;
end
$$;
revoke all on function public.verification_owe_group(text, text[]) from public;

-- verification_bind_groups binds each live group of p_repo that p_entries, a read of its merge queue
-- (merge_window_queues.entries), lists and that no read bound before. Queue order is GitHub's
-- position where an entry has one, then the order of the array. A group's members are the entries
-- up to its last entry in that order, at the heads this read lists. A group stays unbound while an
-- entry up to its last one names no pull request or head: a later read binds it.
create function public.verification_bind_groups(p_repo text, p_entries jsonb) returns void
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  return;
end
$$;
revoke all on function public.verification_bind_groups(text, jsonb) from public;
