-- 20261222194400_github_rate_limits_shared_until.up.sql
--
-- GitHub counts an installation's REST calls and its GraphQL points against separate primary
-- limits ("The REST API also has a separate primary rate limit",
-- https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api),
-- and shares its secondary limits between the two, so a scope's row keeps one end for each.
--
--   shared_until          the end of the part of the row's hold that holds every transport
--                         (internal/dispatch/githubapp/ratelimit, SharedWait), which a GraphQL
--                         query waits for; until stays the end a REST call waits for. A REST
--                         primary limit moves until alone (RecordRESTPrimary). Null reads as until.
--   shared_until_writes   how many writes set shared_until; each write of ratelimit.Store adds one.
--   revision              a value of github_rate_limits_revision the trigger gives every insert
--                         and update, of any release, so no two writes share one. Clear deletes a
--                         row only at the revision it read: updated_at is now(), its
--                         transaction's start, which two writes can share.
--
-- A write that does not say which limit it records holds every transport for the whole hold: the
-- trigger sets shared_until to until on any update that leaves shared_until_writes as it was, and
-- a row inserted with no shared_until reads as until. Every write of a release before this
-- migration is such a write. Those releases read until before their REST calls and their queries,
-- so they hold both on every limit any release records; their rate reading's reads go past every
-- hold, as they did before. A rollback is an image rollback alone; the trigger only ever sets
-- shared_until and revision.
--
-- The nullable adds rewrite no row. They and the trigger hold github_rate_limits (one row per
-- scope, a handful per deployment) ACCESS EXCLUSIVE, which every statement on it waits behind;
-- each statement on the table is one short row read or upsert.
alter table github_rate_limits
    add column shared_until timestamptz,
    add column shared_until_writes bigint,
    add column revision bigint;

create sequence github_rate_limits_revision owned by github_rate_limits.revision;

create function github_rate_limits_write() returns trigger language plpgsql as $$
begin
    if tg_op = 'UPDATE' then
        if new.shared_until_writes is not distinct from old.shared_until_writes then
            new.shared_until := new.until;
        end if;
    end if;
    new.revision := nextval('github_rate_limits_revision');
    return new;
end
$$;

create trigger github_rate_limits_write before insert or update on github_rate_limits
    for each row execute function github_rate_limits_write();
