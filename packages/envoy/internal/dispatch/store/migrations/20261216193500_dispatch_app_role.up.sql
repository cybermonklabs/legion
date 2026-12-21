-- 20261216193500_dispatch_app_role.up.sql — the role every request runs as from slice 1c.
--
-- dispatch_app is the request role: the one role each table's viewer policy names, so a policy
-- decides the rows of a request and of nothing else. It is NOLOGIN (nothing connects as it) and
-- NOBYPASSRLS (row security holds it). A request takes the role for the length of its
-- transaction (`set local role dispatch_app`, slice 1c) and gives it back with the transaction.
--
-- The server's login is granted membership WITH SET TRUE, INHERIT FALSE, which is what lets it set
-- the role and nothing more: the membership's INHERIT FALSE, not the role's own NOINHERIT, keeps
-- the login from taking the role's privileges. current_user at migration time is that login,
-- since the runner resets session_authorization and role to their connection defaults before it
-- applies a migration (store.migrate, cmd/dispatch/README.md, "Database migrations").
--
-- The login needs no CREATEROLE once the role exists and it may set the role. Postgres checks
-- CREATEROLE before it checks whether a role exists, and a grant needs the ADMIN option on the
-- role, so the role is made only where pg_roles lacks it, and the grant runs only where the login
-- cannot set the role yet. A deployment whose login lacks CREATEROLE makes the role and the grant
-- beforehand, as envoy-infra's aws:Dispatch bootstrap does (cmd/dispatch/README.md, "Database
-- migrations"); duplicate_object covers a creator that makes the role between the read and the
-- create.
--
-- dispatch_app is granted usage on schema public, and select, insert, update and delete on every
-- table and usage, select and update on every sequence of it, as the server's login holds today,
-- with the same grants as default privileges so a table a later migration makes carries them. The
-- role therefore reaches what the server reaches, and each table's policies, not its privileges,
-- decide its rows. #6138 revoked those grants on the tables of class X in this migration; those
-- revokes are slice 10's, because main's request paths read those tables today
-- (plan v192, task #s1a, "Files").
--
-- This makes a role and grants privileges. It reads, rewrites and refuses no row. The release
-- before this one never sets the role, so it reads and writes as it did, though its login is a
-- member of the role from this migration on (INHERIT FALSE, which gives it none of the role's
-- privileges); rollback is an image rollback, which leaves the role, the membership and the
-- grants in place, held by no statement.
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
