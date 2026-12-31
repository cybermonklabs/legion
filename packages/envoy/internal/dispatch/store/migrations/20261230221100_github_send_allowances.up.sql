-- 20261230221100_github_send_allowances.up.sql
--
-- Stores the hourly shares of GitHub sends that every Dispatch process counts against, for the
-- reads of facts a results answer rests on. It adds:
--
--   github_send_allowances
--                        one row per share (name): the instants of the sends it admitted in the
--                        last hour (sends), on the database's clock. An installation's share
--                        names the installation (results-facts:<installation>). One upsert admits
--                        each send, so two processes never admit the same last send.
--
-- The table is new and starts empty, so the statement takes no lock on an existing relation. No
-- earlier build reads or writes it: an image rollback leaves it in place, unread. The .down.sql
-- drops it.
-- The read role reads the columns of the tables this migration makes; none holds a credential.
create table github_send_allowances (
    name text primary key,
    sends timestamptz[] not null default '{}'
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (name, sends) on public.github_send_allowances to dispatch_reader;
  end if;
end
$$;
