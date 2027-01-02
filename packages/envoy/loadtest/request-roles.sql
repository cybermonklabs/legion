-- The roles that a Dispatch server's migrations make and then name. pg_dump writes no role, but the
-- dump's rows of schema_migrations say that the migration that made one has run, so no migration
-- makes it again on the server that takes the dump. That server needs dispatch_app before the
-- restore reaches a row policy, and dispatch_reader before a later migration grants to it. The dump of
-- a newer server has policies for dispatch_open too.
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
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_open') then
    create role dispatch_open nologin nobypassrls noinherit;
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
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    create role dispatch_reader nologin;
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
