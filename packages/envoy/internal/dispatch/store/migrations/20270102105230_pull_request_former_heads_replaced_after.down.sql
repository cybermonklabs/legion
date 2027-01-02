-- 20270102105230_pull_request_former_heads_replaced_after.down.sql
--
-- Roll every image back past the release that reads the column first. A former head a read kept
-- stays, with its read's time, under the rule of the release before.
-- Locks: ACCESS EXCLUSIVE on pull_request_former_heads, ROW EXCLUSIVE on schema_migrations.
set local lock_timeout = '3s';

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
  insert into pull_request_former_heads (repo, number, head_sha, event_at, left_at)
  select p_new_repo, p_number, f.head_sha, f.event_at, f.left_at
  from pull_request_former_heads f
  where f.repo = p_old_repo and f.number = p_number
  on conflict (repo, number, head_sha) do update
    set event_at = greatest(pull_request_former_heads.event_at, excluded.event_at),
        left_at = greatest(pull_request_former_heads.left_at, excluded.left_at);
  if cutoff is not null then
    delete from pull_request_former_heads f
    where f.repo = p_new_repo and f.number = p_number
      and (f.event_at is null or f.event_at <= cutoff);
  end if;
end $$;

alter table public.pull_request_former_heads drop column replaced_after;
delete from public.schema_migrations where version = 20270102105230;
