-- 20261216193500_dispatch_app_role.up.sql — the role every request runs as from slice 1c.
--
-- dispatch_app is the request role: the one role each table's viewer policy names, so a policy
-- decides the rows of a request and of nothing else. It is NOLOGIN (nothing connects as it), it is
-- NOBYPASSRLS (row security holds it), and it is NOINHERIT, so the server's own login does not
-- take its privileges by membership: a request takes the role for the length of its transaction
-- (`set local role dispatch_app`, slice 1c) and gives it back with the transaction.
--
-- The server's login is granted membership WITH SET TRUE, INHERIT FALSE, which is what lets it set
-- the role and nothing more. current_user at migration time is that login, since the runner resets
-- session_authorization and role to their connection defaults before it applies a migration
-- (store.migrate, cmd/dispatch/README.md, "Database migrations").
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
-- before this one never sets the role and is not a member of it, so it reads and writes as it did;
-- rollback is an image rollback, which leaves the role and its grants in place, held by no
-- statement.
do $$
begin
  create role dispatch_app nologin nobypassrls noinherit;
exception
  when duplicate_object or unique_violation then
    null;
end
$$;

do $$
begin
  grant dispatch_app to current_user with set true, inherit false;
end
$$;

grant usage on schema public to dispatch_app;
grant select, insert, update, delete on all tables in schema public to dispatch_app;
grant usage, select, update on all sequences in schema public to dispatch_app;
alter default privileges in schema public grant select, insert, update, delete on tables to dispatch_app;
alter default privileges in schema public grant usage, select, update on sequences to dispatch_app;
