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

alter table delivery_check_catchups
    drop column poll_since,
    drop column listing_until,
    drop column pending_until,
    drop column deleted,
    drop column in_progress,
    drop column stop_reason;
