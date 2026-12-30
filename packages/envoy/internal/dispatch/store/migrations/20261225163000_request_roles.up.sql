-- Request SQL requires a non-owner role; existing owner-connected builds retain their privileges.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_app') then
    create role dispatch_app nologin nobypassrls noinherit;
  end if;
exception when duplicate_object or unique_violation then null;
end
$$;

do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_row_limited') then
    create role dispatch_row_limited nologin;
  end if;
exception when duplicate_object or unique_violation then null;
end
$$;

do $$
begin
  if not pg_catalog.pg_has_role(current_user, 'dispatch_app', 'SET') then
    grant dispatch_app to current_user with set true, inherit false;
  end if;
end
$$;

grant usage on schema public to dispatch_app;
grant select, insert, update, delete on all tables in schema public to dispatch_app;
grant usage, select, update on all sequences in schema public to dispatch_app;
alter default privileges in schema public grant select, insert, update, delete on tables to dispatch_app;
alter default privileges in schema public grant usage, select, update on sequences to dispatch_app;
