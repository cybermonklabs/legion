-- commit_pull_read_minutes: the permits each GitHub App installation's commit-pulls reads took in
--   each minute of the database's clock, one for each request sent with that installation's token
--   (delivery.TakeCommitPullRead). A read whose GitHub client holds its repository's installation
--   in memory takes its first permit before it sends anything, and starts only while the 63 minutes
--   up to then hold fewer than 2,000; any other read starts unasked. Each later request of a read
--   is counted whatever the rows hold.
create table commit_pull_read_minutes (
    installation bigint not null,
    minute timestamptz not null,
    used bigint not null check (used > 0),
    primary key (installation, minute)
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (installation, minute, used) on public.commit_pull_read_minutes to dispatch_reader;
  end if;
end
$$;
