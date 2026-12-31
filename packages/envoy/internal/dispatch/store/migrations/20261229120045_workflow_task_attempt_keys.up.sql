-- Issue lists count and pick attempt keys here before fetching the selected bodies.
-- Install the triggers before the release pass copies earlier attempts in bounded transactions.
-- Publish the source attempts alone when using logical replication. The ALWAYS triggers maintain this projection on the subscriber.
set local lock_timeout = '500ms';

create table public.workflow_task_attempt_keys (
  issue_key text not null,
  id uuid not null,
  task_id text not null,
  task_key text not null,
  started_at timestamptz not null,
  plan_id text not null,
  team_project text not null,
  primary key (issue_key, id),
  foreign key (issue_key, id) references public.workflow_task_attempts (issue_key, id) on update cascade on delete cascade
);

create index workflow_task_attempt_keys_step_prefix
  on public.workflow_task_attempt_keys (issue_key, task_id, started_at, id) where plan_id <> '';

grant select (issue_key, id, task_id, task_key, started_at, plan_id, team_project)
  on public.workflow_task_attempt_keys to dispatch_reader;

create table public.workflow_task_attempt_keys_fill (
  singleton boolean primary key default true constraint workflow_attempt_key_fill_one_row check (singleton),
  after_issue_key text,
  after_id uuid,
  ceiling_issue_key text,
  ceiling_id uuid,
  done boolean not null default false
);
insert into public.workflow_task_attempt_keys_fill default values;
grant select (singleton, after_issue_key, after_id, ceiling_issue_key, ceiling_id, done)
  on public.workflow_task_attempt_keys_fill to dispatch_reader;

create function public.workflow_task_attempt_keys_write() returns trigger
  language plpgsql set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op = 'DELETE' then
    delete from public.workflow_task_attempt_keys where (issue_key, id) = (old.issue_key, old.id);
    return null;
  end if;
  if tg_op = 'UPDATE' and (old.issue_key, old.id) is distinct from (new.issue_key, new.id) then
    delete from public.workflow_task_attempt_keys where (issue_key, id) = (old.issue_key, old.id);
  end if;
  insert into public.workflow_task_attempt_keys (issue_key, id, task_id, task_key, started_at, plan_id, team_project)
    values (new.issue_key, new.id, new.task_id, new.task_key, new.started_at, new.plan_id, new.team_project)
    on conflict (issue_key, id) do update set
      task_id = excluded.task_id, task_key = excluded.task_key, started_at = excluded.started_at,
      plan_id = excluded.plan_id, team_project = excluded.team_project;
  return null;
end
$$;

create trigger workflow_task_attempt_keys_insert after insert on public.workflow_task_attempts
  for each row execute function public.workflow_task_attempt_keys_write();
create trigger workflow_task_attempt_keys_update
  after update of issue_key, id, task_id, task_key, started_at, plan_id, team_project on public.workflow_task_attempts
  for each row when (
    (old.issue_key, old.id, old.task_id, old.task_key, old.started_at, old.plan_id, old.team_project) is distinct from
    (new.issue_key, new.id, new.task_id, new.task_key, new.started_at, new.plan_id, new.team_project)
  ) execute function public.workflow_task_attempt_keys_write();
create trigger workflow_task_attempt_keys_delete after delete on public.workflow_task_attempts
  for each row execute function public.workflow_task_attempt_keys_write();
alter table public.workflow_task_attempts enable always trigger workflow_task_attempt_keys_insert;
alter table public.workflow_task_attempts enable always trigger workflow_task_attempt_keys_update;
alter table public.workflow_task_attempts enable always trigger workflow_task_attempt_keys_delete;
