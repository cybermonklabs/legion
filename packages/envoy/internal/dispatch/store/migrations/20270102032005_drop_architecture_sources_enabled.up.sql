-- 20270102032005_drop_architecture_sources_enabled.up.sql
--
-- Production held true on each row on 1 January 2027. If a row holds false, the migration fails and changes nothing.
--
-- Lock, to the commit: ACCESS EXCLUSIVE on architecture_sources, for a catalog-only change.
--
-- No .down.sql: no release at or above the rollback floor uses the column.
set local lock_timeout = '500ms';
lock table public.architecture_sources in access exclusive mode;

do $$
begin
  if exists (select from public.architecture_sources where not enabled) then
    raise exception 'architecture_sources holds a source that is turned off, and every supported release reads it'
      using hint = 'Remove the source in Settings, or set its enabled to true, then migrate again.';
  end if;
end
$$;

-- legion-envoy-vX.Y.Z stopped using architecture_sources.enabled.
-- squawk-ignore ban-drop-column
alter table public.architecture_sources drop column enabled;
