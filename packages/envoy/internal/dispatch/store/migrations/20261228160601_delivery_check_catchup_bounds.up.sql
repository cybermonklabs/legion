-- 20261228160601_delivery_check_catchup_bounds.up.sql
--
-- A PR-checks catch-up request (delivery_check_catchups, delivery.DeliveryCheckCatchup) pins its
-- listing window when it is made, records the runs it proved deleted apart from the runs it read
-- and the runs it could not read, and records why a pass stopped it.
--
-- The insert trigger now fills, beside workflow_path and settings_saved_at:
--   poll_since: where the five-minute listing's window started when the request was made, to the
--     second: an hour before that listing's recorded progress over the settings' PR-checks
--     workflow and production jobs (step runs/pr_checks/production, its scope written as
--     delivery.runsStepScope writes it), or, with none, the progress of the release before
--     (step runs/pr_checks) where it passed the settings' save by more than an hour and no stored
--     run of the window holds a job row under other production settings; never earlier than 28
--     days (672 hours) before the request. A scope this trigger spells otherwise than the Go code
--     finds no progress, and the bound falls back to an earlier start, never to a later one.
--   listing_until: the request's time, rounded up to the second, so a run created in the request's
--     own second, before the request, is inside the listing.
--   listing_since: for an ordinary request, poll_since. For a reread (reread_proved), the earlier
--     of poll_since and the stored creation of reread_from_run_id, to the second: a bound run
--     created after the old poll's window started never moves the start later. Where Dispatch
--     holds no creation of that run, listing_since stays null and the first pass reads the run
--     from GitHub and records the earlier of the two.
-- A pass that finds listing_since after listing_until stops the request (stop_reason
-- inverted_range); it never records an empty enumeration of an inverted range.
--
-- pending_until is the end of a listing window a pass began, as one it lists whole, and could not
-- finish within its request budget: the next pass lists that window first, before it narrows any
-- other, so a window of up to its page budget is listed in one pass.
--
-- deleted counts the gaps proved deleted (delivery_check_catchup_gaps.outcome 'deleted',
-- 20261228160602), beside open, closed and unavailable; in_progress counts the open gaps whose
-- numbered jobs listing is partway (delivery_check_catchup_gaps.jobs_next_page). A pass writes both
-- with the other counts.
--
-- stop_reason is why a pass stopped the request's enumeration for good: inverted_range,
-- window_over_result_cap (a window that cannot be halved holds more runs than GitHub lists, 1,000),
-- window_over_pass_budget (a window that cannot be halved takes more listing pages than one pass's
-- budget leaves; one that can be halved is halved instead),
-- no_listing_bound (no listing start was pinned) or reread_bound_not_found (GitHub answers 404 or
-- 410 to the read of reread_from_run_id, whose creation Dispatch does not hold). A stopped request
-- is finished: no pass reads it again, and it never passes the merge gate, which needs no
-- stop_reason.
--
-- Catalog changes alone: nullable columns with no default and a replaced trigger function, which
-- read and rewrite no row. The release before never names delivery_check_catchups.
alter table delivery_check_catchups
    add column poll_since timestamptz,
    add column listing_until timestamptz,
    add column pending_until timestamptz,
    -- deleted and in_progress count the runs of one workflow's enumeration, which integer holds.
    -- squawk-ignore prefer-bigint-over-int
    add column deleted integer,
    -- squawk-ignore prefer-bigint-over-int
    add column in_progress integer,
    add column stop_reason text;

create or replace function delivery_check_catchups_scope() returns trigger language plpgsql as $$
declare
  settings delivery_settings%rowtype;
  workflow_scope text;
  production_scope text;
  progress timestamptz;
  earliest timestamptz;
  anchor timestamptz;
begin
  select * into settings from delivery_settings s where s.singleton;
  if not found then
    return new;
  end if;
  new.workflow_path := coalesce(new.workflow_path, settings.pr_checks_workflow_path);
  new.settings_saved_at := coalesce(new.settings_saved_at, settings.updated_at);
  new.listing_until := coalesce(new.listing_until, date_trunc('second', new.requested_at)
    + case when new.requested_at > date_trunc('second', new.requested_at) then interval '1 second' else interval '0 seconds' end);
  if lower(new.repo) <> lower(settings.deploy_repo) or new.workflow_path is distinct from settings.pr_checks_workflow_path then
    return new;
  end if;

  if new.poll_since is null then
    earliest := new.requested_at - interval '672 hours';
    workflow_scope := settings.deploy_repo || ' ' || settings.pr_checks_workflow_path;
    select workflow_scope || ' production=[' || coalesce(string_agg(to_json(j.name)::text, ' ' order by j.position), '')
        || '] apply=' || coalesce(to_json(settings.production_apply_step_name)::text, 'none')
      into production_scope
      from unnest(settings.production_job_names) with ordinality as j (name, position);
    select p.through into progress from delivery_reconcile_progress p
      where p.step = 'runs/pr_checks/production' and p.scope = production_scope;
    if progress is null then
      select p.through into progress from delivery_reconcile_progress p
        where p.step = 'runs/pr_checks' and p.scope = workflow_scope and p.through > settings.updated_at + interval '1 hour';
      if progress is not null and exists (
        select from delivery_runs r
        where r.repo = settings.deploy_repo and r.kind = 'pr_checks'
          and coalesce(r.created_at, r.started_at) >= earliest
          and coalesce(r.created_at, r.started_at) < progress - interval '1 hour'
          and exists (
            select from delivery_run_jobs j
            where j.repo = r.repo and j.run_id = r.run_id
              and j.apply_step is distinct from
                case when j.name = any(settings.production_job_names) then settings.production_apply_step_name end)
      ) then
        progress := null;
      end if;
    end if;
    new.poll_since := date_trunc('second', greatest(earliest, progress - interval '1 hour'));
  end if;

  if new.listing_since is null then
    if new.reread_proved then
      select r.created_at into anchor from delivery_runs r
        where r.repo = settings.deploy_repo and r.run_id = new.reread_from_run_id and r.created_at is not null;
      if anchor is not null then
        new.listing_since := least(new.poll_since, date_trunc('second', anchor));
      end if;
    else
      new.listing_since := new.poll_since;
    end if;
  end if;
  return new;
end;
$$;

-- The read role dispatch_reader reads each column this migration adds. None holds a key, a token
-- or a hash.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (deleted, in_progress, listing_until, pending_until, poll_since, stop_reason)
    on public.delivery_check_catchups to dispatch_reader;
end
$$;
