create or replace function delivery_check_catchups_scope() returns trigger language plpgsql as $$
declare
  settings_path text;
  settings_saved timestamptz;
begin
  select s.pr_checks_workflow_path, s.updated_at into settings_path, settings_saved
    from delivery_settings s where s.singleton;
  new.workflow_path := coalesce(new.workflow_path, settings_path);
  new.settings_saved_at := coalesce(new.settings_saved_at, settings_saved);
  return new;
end;
$$;

drop function delivery_check_catchups_plant(text, text, timestamptz, timestamptz);
alter table delivery_check_catchups
    drop column listing_until,
    drop column listing_windows,
    drop column planted_run_id,
    drop column planted_run_seen,
    drop column unknown_reason;
