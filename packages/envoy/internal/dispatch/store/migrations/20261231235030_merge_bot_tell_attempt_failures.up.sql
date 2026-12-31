-- failed_at and failure are the time and the error of the merge bot's last failed try at telling a
-- departure (mergebotstore.RecordTellFailureTx). Store.UntoldLeft reads the departures that no try
-- failed first, then the others by their last failure, the oldest first, so departures that fail
-- again and again cannot keep a new one from being told. mergebotstore.InsertTellTx deletes the
-- row when merge_bot_tells records the departure as told, also where GitHub refused its comment
-- for good. Both are null on a row that records a write alone (mergebotstore.ClaimTellPostTx).
--
-- A plain nullable add with no default is a catalog change that rewrites no row, so it holds
-- merge_bot_tell_attempts ACCESS EXCLUSIVE for milliseconds. The release before this one neither
-- reads nor writes the columns, so the two roll side by side: during the roll, a failure that the
-- release before meets records nothing, and its departure is read with the ones that never failed.
alter table merge_bot_tell_attempts add column failed_at timestamptz, add column failure text;

-- The read role reads them with the row's other columns: an error from GitHub is no credential.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (failed_at, failure) on public.merge_bot_tell_attempts to dispatch_reader;
  end if;
end
$$;
