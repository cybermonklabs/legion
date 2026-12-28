-- 20261228225758_ci_repair_budget.up.sql
--
-- The CI repair step's count of GitHub requests (githubapp.RepairMeter). Each request the repair's
-- GitHub client sends is first counted here, in one transaction under its key's advisory lock; a
-- request the count refuses is not sent. Only the meter writes ci_repair_calls; an operator writes
-- ci_repair_allowances, and `envoy-dispatch ci-repair open` and `close` write ci_repair_open.
--
-- ci_repair_calls: one row each key and database minute.
--   installation_id      the key: the GitHub App installation whose token signs the request, or 0
--                        for a request the App's own key signs (a token mint, an installation
--                        lookup).
--   minute               date_trunc('minute', t) of the admission's database time t.
--   calls                the requests admitted in that minute, or the key's largest allowance where
--                        the database's clock disagreed with the host's (the clock charge).
--   An admission sums the key's rows from 62 minutes before its own minute on, rows ahead of it
--   included, and prunes the key's rows older than 2 hours.
--
-- ci_repair_allowances: an installation's allowance where it is not 1,500 (RepairAllowanceDefault).
--   calls                the most requests the key may have in the summed rows, 1 to 2,000.
--   set_at, reason       when and why an operator set it.
--
-- ci_repair_open: the one row of the fence. The meter refuses every request while opened_at is null
-- and for 62 minutes after it.
--   opened_at            the database time `envoy-dispatch ci-repair open` checked, or null.
--   opened_by            who opened it.
--   builds               the commit of each build that registered as metered. An admission that
--                        finds a live registry row of another commit sets opened_at to null.
--
-- New tables: nothing existing is read, locked or rewritten here, and the release before this one
-- reads none of them, which is what a rolling update requires of a migration
-- (`internal/dispatch/store/README.md`, "Rolling releases"). The fence starts closed, so no build
-- of this release sends a repair request until an operator opens it after the roll.
-- dispatch_reader reads every column of the three tables, since none holds a credential: the
-- census of the meter's counts is read as that role.
create table ci_repair_calls (
    installation_id bigint not null,
    minute timestamptz not null,
    calls bigint not null check (calls > 0),
    primary key (installation_id, minute)
);

create table ci_repair_allowances (
    installation_id bigint primary key,
    calls bigint not null check (calls between 1 and 2000),
    set_at timestamptz not null,
    reason text not null
);

create table ci_repair_open (
    id boolean primary key default true check (id),
    opened_at timestamptz,
    opened_by text,
    builds text[] not null default '{}'
);

insert into ci_repair_open (id) values (true);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (installation_id, minute, calls) on public.ci_repair_calls to dispatch_reader;
    grant select (installation_id, calls, set_at, reason) on public.ci_repair_allowances to dispatch_reader;
    grant select (id, opened_at, opened_by, builds) on public.ci_repair_open to dispatch_reader;
  end if;
end
$$;
