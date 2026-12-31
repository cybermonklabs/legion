-- waited_at is the database time of the merge bot's latest recorded wait at a completed staging run's
-- conclusion for a fact the merge window still owes, such as a member's checks that the window has
-- not read at its head after a loss of CI messages. The bot writes it at most every 3 minutes while
-- it waits (mergebot.StagingWaitMark). The 30-minute verdict budget of a completed run counts from
-- the later of completed_at and waited_at, so the wait counts against no member. The column has no
-- default: an earlier build writes without it, and its stall budget counts from completed_at alone.
set local lock_timeout = '3s';
alter table "public"."merge_bot_staging_pushes" add column "waited_at" timestamptz;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("waited_at") on "public"."merge_bot_staging_pushes" to dispatch_reader;
  end if;
end
$$;
