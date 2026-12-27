-- Record the evidence a PR-checks catch-up needs before it can certify merge gate check 4: the
-- window pinned when the request is made (listing_since, listing_until), each listed part's bounds
-- and page count (listing_windows), a run the listing must see (planted_run_id, planted_run_seen),
-- and why a request ended unknown instead of enumerated (unknown_reason).
alter table delivery_check_catchups
    add column listing_until timestamptz,
    add column listing_windows jsonb not null default '[]',
    add column planted_run_id bigint,
    add column planted_run_seen boolean not null default false,
    add column unknown_reason text;

create function delivery_check_catchups_plant(repository text, workflow text, first_at timestamptz, last_at timestamptz)
returns bigint language sql stable as $$
    select r.run_id from delivery_runs r
    where r.repo = repository and r.kind = 'pr_checks'
      and (r.workflow_path = workflow
        or (strpos(workflow, '/') = 0 and r.workflow_path = '.github/workflows/' || workflow)
        or (strpos(r.workflow_path, '/') = 0 and workflow = '.github/workflows/' || r.workflow_path))
      and coalesce(r.created_at, r.started_at) between first_at and last_at
    order by coalesce(r.created_at, r.started_at) desc, r.run_id desc limit 1;
$$;

create or replace function delivery_check_catchups_scope() returns trigger language plpgsql as $$
declare
  settings delivery_settings%rowtype;
  workflow_scope text;
  production_scope text;
  progress timestamptz;
  earliest timestamptz;
begin
  select * into settings from delivery_settings s where s.singleton;
  new.workflow_path := coalesce(new.workflow_path, settings.pr_checks_workflow_path);
  new.settings_saved_at := coalesce(new.settings_saved_at, settings.updated_at);
  new.listing_until := date_trunc('second', new.requested_at);

  if lower(new.repo) <> lower(settings.deploy_repo) or new.workflow_path is distinct from settings.pr_checks_workflow_path then
    return new;
  end if;
  if new.reread_proved and new.listing_since is null then
    select r.created_at into new.listing_since from delivery_runs r
    where r.repo = settings.deploy_repo and r.run_id = new.reread_from_run_id;
  elsif new.listing_since is null then
    earliest := new.listing_until - interval '672 hours';
    workflow_scope := settings.deploy_repo || ' ' || settings.pr_checks_workflow_path;
    select workflow_scope || ' production=[' || coalesce(string_agg(to_json(j.name)::text, ' ' order by j.position), '')
      || '] apply=' || coalesce(to_json(settings.production_apply_step_name)::text, 'none')
      into production_scope from unnest(settings.production_job_names) with ordinality as j(name, position);
    select p.through into progress from delivery_reconcile_progress p
    where p.step = 'runs/pr_checks/production' and p.scope = production_scope;
    if progress is null then
      select p.through into progress from delivery_reconcile_progress p
      where p.step = 'runs/pr_checks' and p.scope = workflow_scope
        and p.through > settings.updated_at + interval '1 hour';
      if exists (
        select from delivery_runs r join delivery_run_jobs j using (repo, run_id)
        where r.repo = settings.deploy_repo and r.kind = 'pr_checks'
          and coalesce(r.created_at, r.started_at) >= earliest
          and coalesce(r.created_at, r.started_at) < progress - interval '1 hour'
          and j.apply_step is distinct from case when j.name = any(settings.production_job_names) then settings.production_apply_step_name end
      ) then
        progress := null;
      end if;
    end if;
    new.listing_since := greatest(earliest, progress - interval '1 hour');
  end if;
  new.listing_since := date_trunc('second', new.listing_since);
  new.planted_run_id := delivery_check_catchups_plant(settings.deploy_repo, new.workflow_path, new.listing_since, new.listing_until);
  return new;
end;
$$;
