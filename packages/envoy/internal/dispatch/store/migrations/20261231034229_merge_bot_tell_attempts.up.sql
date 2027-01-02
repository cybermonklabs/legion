-- replaces: 20261231034229_merge_bot_tell_attempts.up.sql sha256:603272c688c18f7024a5d755d44691951361209322ced92fe78ff7e1431d4dbc
-- A database that ran the first text has the same table: the two texts differ in this header alone.
--
-- 20261231034229_merge_bot_tell_attempts.up.sql: the table merge_bot_tell_attempts, keyed as
-- merge_bot_tells is, with the time of the merge bot's last write of a departure comment on a pull
-- request with no issue. number is an integer, as in merge_bot_tells. The merge bot does not read
-- or write the table: 20270101021704 moves its rows into merge_bot_tells as tries and drops it.
create table merge_bot_tell_attempts (
    repo text not null,
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    head text not null,
    staging uuid not null,
    attempted_at timestamptz,
    primary key (repo, number, head, staging)
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (repo, number, head, staging, attempted_at) on public.merge_bot_tell_attempts to dispatch_reader;
  end if;
end
$$;
