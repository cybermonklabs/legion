-- Before an older intake can serve, run this file as the migration role in one transaction
-- with psql -v ON_ERROR_STOP=1 --single-transaction -f <file>. Keep builds that would reapply
-- the drop from starting until the rollback is complete. A timeout rolls back the whole file.
-- Restoring the trigger affects future inserts. It cannot repair a stale row from an early rollback.
set local lock_timeout = '500ms';

CREATE FUNCTION public.legion_observations_current() RETURNS trigger
    LANGUAGE plpgsql SECURITY DEFINER
    SET search_path = pg_catalog, public, pg_temp
    AS $$
begin
  with ordered as (
    select written.project, written.issue_key, written.field, written.value, written.observed_at,
      coalesce(written.changed_at, written.observed_at) as moment,
      coalesce(lag(written.value) over (
        partition by written.project, written.issue_key, written.field order by written.observed_at
      ), held.value) as before
    from written
    left join legion_current held
      on held.project = written.project and held.issue_key = written.issue_key and held.field = written.field
  ), newest as (
    select distinct on (project, issue_key, field) project, issue_key, field, value, observed_at
    from ordered
    order by project, issue_key, field, observed_at desc
  ), moved as (
    select distinct on (project, issue_key, field) project, issue_key, field, moment
    from ordered
    -- A field's first row has no predecessor, and null is distinct from every value it holds.
    where before is distinct from value
    order by project, issue_key, field, observed_at desc
  )
  insert into legion_current (project, issue_key, field, value, observed_at, changed_at)
  select newest.project, newest.issue_key, newest.field, newest.value, newest.observed_at, moved.moment
  from newest
  left join moved
    on moved.project = newest.project and moved.issue_key = newest.issue_key and moved.field = newest.field
  on conflict (project, issue_key, field) do update
     set value = excluded.value, observed_at = excluded.observed_at,
         changed_at = coalesce(excluded.changed_at, legion_current.changed_at)
   where excluded.observed_at > legion_current.observed_at;
  return null;
end;
$$;

revoke all on function public.legion_observations_current() from public;

CREATE TRIGGER legion_observations_current AFTER INSERT ON public.legion_observations
  REFERENCING NEW TABLE AS written
  FOR EACH STATEMENT EXECUTE FUNCTION public.legion_observations_current();

delete from public.schema_migrations where version = 20270102105105;
