-- 20261225163000_request_roles.up.sql: the role that each request's statements run as, and the role
-- that a policy names to hide a row from the read-only login.
--
-- dispatch_app is the request role. Nothing logs in as it (NOLOGIN) and it cannot bypass row
-- security (NOBYPASSRLS). The server's login may set it (WITH SET TRUE) and takes none of its
-- privileges (INHERIT FALSE). It holds on every table and sequence of schema public what the
-- server's own login uses there, and the default privileges give it the same on each table and
-- sequence that a later migration makes. So a table's policies decide the rows a request reads and
-- writes, and its privileges do not.
--
-- dispatch_row_limited holds no privilege and owns nothing. The read-only login is a member of it.
-- A deployment can make that role before this migration does, so both roles are made only where
-- they are missing.
--
-- Postgres checks CREATEROLE before it checks that a role exists, and a grant needs the ADMIN
-- option. So a login without CREATEROLE applies this file once an administrator has made both roles
-- and granted dispatch_app to it, as the bootstrap of envoy-infra's aws:Dispatch does.
--
-- This locks no table and reads and writes no row. The release before this one never sets
-- dispatch_app, so it reads and writes as it did, and an image rollback needs no change here.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_app') then
    create role dispatch_app nologin nobypassrls noinherit;
  end if;
exception
  when duplicate_object or unique_violation then
    null;
end
$$;

do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_row_limited') then
    create role dispatch_row_limited nologin;
  end if;
exception
  when duplicate_object or unique_violation then
    null;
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
