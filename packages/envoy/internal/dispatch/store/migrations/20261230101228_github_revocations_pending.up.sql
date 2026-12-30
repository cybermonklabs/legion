-- Retain pending revocations and their read policy until replay applies them.
create table github_revocations_pending (
    delivery_guid text primary key check (delivery_guid <> ''),
    github_user_id bigint not null check (github_user_id > 0),
    received_at timestamptz not null,
    cached_app_only boolean not null default false,
    next_attempt_at timestamptz not null default statement_timestamp(),
    attempts bigint not null default 0 check (attempts >= 0)
);

-- The table is empty and no deployed build reads it yet.
-- squawk-ignore require-concurrent-index-creation
create index github_revocations_pending_user on github_revocations_pending (github_user_id);

-- dispatch_reader reads every column, since none holds a credential.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (delivery_guid, github_user_id, received_at, cached_app_only, next_attempt_at, attempts)
      on public.github_revocations_pending to dispatch_reader;
  end if;
end
$$;
