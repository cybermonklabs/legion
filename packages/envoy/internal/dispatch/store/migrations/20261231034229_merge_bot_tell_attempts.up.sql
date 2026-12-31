-- merge_bot_tell_attempts holds the time of the merge bot's last write of a departure comment on a
-- pull request with no issue, keyed as merge_bot_tells is. mergebotstore.ClaimTellPostTx records
-- it before the bot sends the write, and refuses a second write until GitHub's list of the pull
-- request's comments has had time to show the first. mergebotstore.RecordTellPostTx deletes the
-- row when merge_bot_tells records the comment. number is an integer, as in merge_bot_tells.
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
