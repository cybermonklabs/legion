-- The roles of a Dispatch server's requests, as its migrations make them. A dump holds the row
-- policies that name dispatch_app, and pg_dump writes no role into it, so the server that takes the
-- dump needs the role before the restore reaches a policy.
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
