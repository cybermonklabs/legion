-- The read GitHub owes an architecture source, held on its row, so that only this state starts a
-- read of GitHub (architecture.Importer). read_owed_at is the now() of the first mark no read has
-- served yet, and null while no read is owed; read_marks counts the marks ever written. An event
-- writes its mark in the transaction that claims the event: a push's delivery, a grant or an end of
-- the App's access, a save in Settings, a person's sync; the hourly mark marks a source no answer of
-- GitHub reached for a day. read_claim is the id of the read that holds the source, and
-- read_claim_until the now() after which another read may take it. A read stores its result only
-- while read_claim is still its own, and clears read_owed_at only if read_marks did not move since
-- its claim. settings_saves counts the saves in Settings: a read stores its result only while the
-- count is the one its claim read, so a read of the settings a save replaced stores nothing, and the
-- save leaves the claim in place, so no other read starts beside it. answered_at is the now() of the
-- latest read GitHub answered: the notes stored, the notes refused for what they hold, or the App's
-- access refused; answered_marks is the read_marks that read's claim read, so a person's sync whose
-- mark is at or below it has a stored answer that covers its mark. A read GitHub did not answer (a
-- 5xx, a rate limit, a network failure, a deadline) leaves the source owed, adds 1 to read_failures
-- and sets read_retry_at, 1 minute after the first such read and doubling to an hour.
-- The backfill makes each enabled source with a null succeeded_at owed, as the release before
-- marks a source due, and takes answered_at from last_sync_at where a read was recorded; the hourly
-- mark also marks a source whose succeeded_at the release before set to null.
-- Nullable columns, and bigint columns whose constant default PostgreSQL stores in the catalog,
-- rewrite no row; the backfill updates one row per configured source. The release before neither
-- reads nor writes these columns. An image rollback leaves them in place; no down migration is
-- needed.
-- dispatch_reader reads the nine columns, since none holds a credential: read_claim is a random id
-- that lets no one write.
alter table architecture_sources
    add column read_owed_at timestamptz,
    add column read_marks bigint not null default 0,
    add column read_claim text,
    add column read_claim_until timestamptz,
    add column read_retry_at timestamptz,
    add column read_failures bigint not null default 0,
    add column answered_at timestamptz,
    add column answered_marks bigint not null default 0,
    add column settings_saves bigint not null default 0;
update architecture_sources set read_owed_at = now() where enabled and succeeded_at is null;
update architecture_sources set answered_at = last_sync_at where succeeded_at is not null;
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (answered_at, answered_marks, read_claim, read_claim_until, read_failures, read_marks, read_owed_at,
    read_retry_at, settings_saves)
    on public.architecture_sources to dispatch_reader;
end
$$;
