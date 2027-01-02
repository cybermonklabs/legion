-- 20270102114500_pull_request_commit_reading_columns.up.sql: the item of a pull request gets the last stored reading of its commits.
--
-- A reading is the list of issue keys that the commit messages name, with the commit, the base and the rule that it was read for.
-- Five columns of pull_request_heads hold it so far.
set local lock_timeout = '1s';
alter table public.pull_request_items
    add column commit_reading_head text,
    add column commit_reading_base text,
    -- squawk-ignore prefer-bigint-over-int
    add column commit_reading_version integer,
    add column commit_reading_keys text[],
    add column commit_reading_trailer_keys text[];

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (commit_reading_head, commit_reading_base, commit_reading_version, commit_reading_keys, commit_reading_trailer_keys) on public.pull_request_items to dispatch_reader;
    end if;
end
$$;
