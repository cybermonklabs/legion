-- merge_bot_tell_attempts holds the merge bot's tries at telling a departure, keyed as
-- merge_bot_tells is. attempted_at is the time of the last write of a departure comment on a pull
-- request with no issue: mergebotstore.ClaimTellPostTx records it before the bot sends the write,
-- and refuses a second write until GitHub's list of the pull request's comments has had time to
-- show the first. failed_at and failure are the time and the error of the last try that failed
-- (mergebotstore.RecordTellFailureTx): Store.UntoldLeft reads a departure that failed after the
-- ones that never failed, the least recent failure first. refused_at is the time GitHub refused the
-- comment for good: Store.UntoldLeft answers the departure no more. mergebotstore.InsertTellTx
-- deletes the row when merge_bot_tells records the departure as told. number is an integer, as in
-- merge_bot_tells.
create table merge_bot_tell_attempts (
    repo text not null,
    -- squawk-ignore prefer-bigint-over-int
    number integer not null,
    head text not null,
    staging uuid not null,
    attempted_at timestamptz,
    failed_at timestamptz,
    failure text,
    refused_at timestamptz,
    primary key (repo, number, head, staging)
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (repo, number, head, staging, attempted_at, failed_at, failure, refused_at) on public.merge_bot_tell_attempts to dispatch_reader;
  end if;
end
$$;
