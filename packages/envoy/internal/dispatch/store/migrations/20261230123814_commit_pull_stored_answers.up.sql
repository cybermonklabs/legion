-- github_send_allowances: how many requests to GitHub each share of them used in each minute of the
--   database's clock, for every Dispatch process, kept as far back as the share's window
--   (githubsend). A share's key names it. The first share is commit-pulls:<installation>, the
--   commit-pulls reads of one GitHub App installation (delivery.TakeCommitPullRead): a read whose
--   GitHub client holds its repository's installation in memory takes its first use before it sends
--   anything, and starts only while the 63 minutes up to then hold fewer than 2,000; any other read
--   starts unasked. Each later request of a read is counted whatever the rows hold.
create table github_send_allowances (
    share text not null,
    minute timestamptz not null,
    used bigint not null check (used > 0),
    primary key (share, minute)
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (share, minute, used) on public.github_send_allowances to dispatch_reader;
  end if;
end
$$;
