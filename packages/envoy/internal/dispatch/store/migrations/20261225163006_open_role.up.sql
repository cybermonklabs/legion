-- 20261225163006_open_role.up.sql - the role of a request while nothing can be hidden from anybody.
--
-- dispatch_open is a member of dispatch_app and has no right of its own, so a grant names dispatch_app alone. A policy
-- on each table that requests use admits it to every row, and PostgreSQL then plans a request's read as the owner's.
--
-- It is the first file of its release: a login that may not make the role stops here, before a table is closed.
do $$
begin
  begin
    if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_open') then
      create role dispatch_open nologin nobypassrls;
    end if;
  exception when duplicate_object or unique_violation then null;
  end;
  begin
    if not pg_catalog.pg_has_role('dispatch_open', 'dispatch_app', 'USAGE') then
      grant dispatch_app to dispatch_open with inherit true, set false;
    end if;
  exception when unique_violation then null;
  end;
  begin
    if not pg_catalog.pg_has_role(current_user, 'dispatch_open', 'SET') then
      grant dispatch_open to current_user with set true, inherit false;
    end if;
  exception when unique_violation then null;
  end;
exception when insufficient_privilege then
  raise exception using errcode = 'insufficient_privilege', message = pg_catalog.format(
    'the login %1$I may not make the role dispatch_open or grant it dispatch_app, so the migration stopped before it changed anything. '
    'A database administrator runs "create role dispatch_open nologin" unless the role exists, '
    'then "grant dispatch_app to dispatch_open with inherit true, set false" and "grant dispatch_open to %1$I with set true, inherit false". '
    'Then run the migration again.', current_user);
end
$$;
