-- Revisit live tester receipts accepted before Dispatch pinned the head of their launch's pull request.

select public.check_scope_owe_issue(candidates.issue_key)
from (
  select distinct r.issue_key
  from public.workflow_run_reports r
  join public.workflow_run_launches l using (issue_key, run_id, launch)
  join public.workflow_task_slots s on (s.issue_key, s.attempt) = (r.issue_key, r.run_id)
  join public.workflow_task_attempts a on (a.issue_key, a.id) = (r.issue_key, r.run_id)
  join public.issues i on i.key = r.issue_key
  join public.schema_migrations tested on tested.version = 20261231045220
  join public.events e on e.issue_key = r.issue_key and e.type = 'workflow.report.accepted'
    and e.payload->>'receipt' = r.id::text and e.payload->>'run' = r.run_id::text
  where r.task_decision = 'waiting' and r.state in ('accepted', 'applied')
    and r.commit_id = ''
    and coalesce(r.check_serial, 0) = 0 and r.awaiting_tested_pull_head is null
    and r.tested_commit = l.placement->>'revision'
    and e.created_at >= tested.applied_at
    and l.placement->>'repository_id' ~ '^[1-9][0-9]*$'
    and l.placement->>'pull_id' ~ '^[1-9][0-9]*$'
    and l.placement->>'pull_request' ~ '^[1-9][0-9]*$'
    and i.closed_at is null and s.closed_at is null and not s.cancelled and not l.retired
    and a.task->'revoked_by_fold' is distinct from 'true'::jsonb
    and (a.task->>'role' = 'tester' or a.task->>'type' = 'testing')
    and not exists (select from public.workflow_run_launches n
      where (n.issue_key, n.run_id) = (l.issue_key, l.run_id) and n.launch > l.launch)
  order by r.issue_key
) candidates;

set local lock_timeout = '500ms';

create table public.pull_request_head_movements (
  repository_id bigint not null,
  pull_id bigint not null,
  number bigint not null,
  event_at timestamptz not null,
  head_sha text not null,
  before_sha text not null,
  signed boolean not null,
  starts_lifetime boolean not null,
  recorded_at timestamptz not null default clock_timestamp(),
  primary key (repository_id, pull_id, number, event_at, head_sha, before_sha, signed, starts_lifetime)
);

alter table only public.pull_request_head_movements enable row level security;
create policy dispatch_row_security on public.pull_request_head_movements to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.pull_request_head_movements
  using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on public.pull_request_head_movements from dispatch_app;

create function public.pull_request_head_movement_without_signature() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if (old.pull_repository_id, old.pull_request_id) is distinct from (new.pull_repository_id, new.pull_request_id) then
    insert into public.pull_request_head_movements
      (repository_id, pull_id, number, event_at, head_sha, before_sha, signed, starts_lifetime)
    values (old.pull_repository_id, old.pull_request_id, old.number, clock_timestamp(), '', '', false, false)
    on conflict do nothing;
  elsif current_setting('dispatch.signed_pull_head_movement', true) is distinct from
    jsonb_build_array(new.pull_repository_id, new.pull_request_id, new.number, new.event_at, new.head_sha)::text then
    insert into public.pull_request_head_movements
      (repository_id, pull_id, number, event_at, head_sha, before_sha, signed, starts_lifetime)
    values (new.pull_repository_id, new.pull_request_id, new.number,
      least(new.event_at, clock_timestamp()), left(new.head_sha, 64), '', false, false)
    on conflict do nothing;
  end if;
  return null;
end $$;

revoke execute on function public.pull_request_head_movement_without_signature() from public;

create trigger pull_request_head_movement_without_signature
  after update of pull_repository_id, pull_request_id, head_sha on public.pull_request_heads
  for each row when (old.pull_repository_id > 0 and old.pull_request_id > 0 and
    (old.pull_repository_id, old.pull_request_id, old.head_sha) is distinct from
    (new.pull_repository_id, new.pull_request_id, new.head_sha))
  execute function public.pull_request_head_movement_without_signature();
