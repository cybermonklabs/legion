package goingrun

// CloseRunsWithoutSources closes what is stored of each ended run from before store.GoingRunShapeWithSources to everybody
// who does not see every project: no row says which projects such a run read, so its steps, frames and plans never get
// their keys. An operator runs it once, before row security is switched on, 7 days or more after the last server that wrote
// such runs has stopped (store/README.md). It takes 100 runs at a time and can be run again. It changes nothing while such a
// run is still in progress, since that run can store more rows.
const CloseRunsWithoutSources = `do $$
declare last uuid := '00000000-0000-0000-0000-000000000000';
begin
  if exists (select from public.going_runs run where coalesce(run.shape, 1) < 2 and run.state in ('queued', 'working', 'waiting')) then
    raise exception 'a command bar run from before its sources were noted is still in progress'
      using hint = 'Dispatch removes such a run 7 days after it was made. Run this again then.';
  end if;
  loop
    with ended as materialized (
      select run.id from public.going_runs run
      where run.id > last and coalesce(run.shape, 1) < 2
        and (exists (select from public.going_run_steps step where step.run_id = run.id and step.target_project_keys is null)
          or exists (select from public.going_run_events frame where frame.run_id = run.id and frame.target_project_keys is null)
          or exists (select from public.going_plans plan where plan.run_id = run.id and plan.target_project_keys is null)
          or exists (select from public.going_plan_rows row where row.run_id = run.id and row.target_project_keys is null)
          or exists (select from public.going_plan_landings landing where landing.run_id = run.id and landing.target_project_keys is null))
      order by run.id limit 100
    ), steps as (
      update public.going_run_steps step set copied_project_keys = '{!}' from ended where step.run_id = ended.id and step.target_project_keys is null
    ), frames as (
      update public.going_run_events frame set copied_project_keys = '{!}' from ended where frame.run_id = ended.id and frame.target_project_keys is null
    ), plans as (
      update public.going_plans plan set copied_project_keys = '{!}' from ended where plan.run_id = ended.id and plan.target_project_keys is null
    ), plan_rows as (
      update public.going_plan_rows row set copied_project_keys = '{!}' from ended where row.run_id = ended.id and row.target_project_keys is null
    ), landings as (
      update public.going_plan_landings landing set copied_project_keys = '{!}' from ended where landing.run_id = ended.id and landing.target_project_keys is null
    )
    select (select ended.id from ended order by ended.id desc limit 1) into last;
    commit;
    exit when last is null;
  end loop;
end $$`
