-- 20270102105230_pull_request_former_heads_replaced_after.up.sql
--
-- A former head that a read of GitHub keeps, with no `before` to name it, carries the earliest
-- moment its head can have been replaced: the event time of the pull_request_heads row before the
-- read, or -infinity where that row has none. A close or a reopen that moves the bound of the
-- lifetime to that moment or later then removes the former head, though the read itself, whose time
-- event_at holds, came later. A push after that moment that names the head as its `before` gives
-- its exact time and clears the column. Null for a former head that a push named.
--
-- check_states_rekey_former_heads copies the column when two spellings of a repository become one.
-- It removes a former head a read kept where that moment is before the later bound of the two
-- rows, and keeps one a push named on either row as a push's, at the later time.
--
-- Additive: the release before names its columns of pull_request_former_heads, and its rows, all of
-- them named by a push, keep null. A nullable column with no default is a catalog change that
-- rewrites no row.
--
-- Locks: ACCESS EXCLUSIVE on pull_request_former_heads, which each write of a pull request's head
-- can write.
set local lock_timeout = '3s';

alter table public.pull_request_former_heads add column replaced_after timestamptz;

do $$
begin
    if exists (select from pg_roles where rolname = 'dispatch_reader') then
        grant select (replaced_after) on public.pull_request_former_heads to dispatch_reader;
    end if;
end $$;

create or replace function public.check_states_rekey_former_heads(p_old_repo text, p_new_repo text, p_number integer) returns void
    language plpgsql
    as $$
declare
  cutoff timestamptz;
begin
  if p_old_repo = p_new_repo then
    return;
  end if;
  select greatest(s.opened_at, o.opened_at,
           case when s.state <> 'merged' then s.closed_at end,
           case when o.state <> 'merged' then o.closed_at end)
    into cutoff
    from pull_request_heads s, pull_request_heads o
   where s.repo = p_new_repo and s.number = p_number
     and o.repo = p_old_repo and o.number = p_number;
  if not found then
    return;
  end if;
  update pull_request_heads s
     set closed_at = greatest(s.closed_at, o.closed_at),
         opened_at = greatest(s.opened_at, o.opened_at)
    from pull_request_heads o
   where s.repo = p_new_repo and s.number = p_number
     and o.repo = p_old_repo and o.number = p_number;
  insert into pull_request_former_heads (repo, number, head_sha, event_at, left_at, replaced_after)
  select p_new_repo, p_number, f.head_sha, f.event_at, f.left_at, f.replaced_after
  from pull_request_former_heads f
  where f.repo = p_old_repo and f.number = p_number
  on conflict (repo, number, head_sha) do update
    set event_at = greatest(pull_request_former_heads.event_at, excluded.event_at),
        left_at = greatest(pull_request_former_heads.left_at, excluded.left_at),
        replaced_after = case
          when pull_request_former_heads.replaced_after is null or excluded.replaced_after is null then null
          else greatest(pull_request_former_heads.replaced_after, excluded.replaced_after) end;
  if cutoff is not null then
    delete from pull_request_former_heads f
    where f.repo = p_new_repo and f.number = p_number
      and (f.event_at is null or (f.replaced_after is null and f.event_at <= cutoff) or f.replaced_after < cutoff);
  end if;
end $$;
