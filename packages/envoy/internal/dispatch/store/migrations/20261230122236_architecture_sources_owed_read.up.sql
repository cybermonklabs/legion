-- The read GitHub owes an architecture source, held on its row, so that only this state starts a
-- read of GitHub (architecture.Importer). read_owed_at is the now() of the first mark no read has
-- served yet, and null while no read is owed; read_marks counts the marks ever written. A push
-- or a person's sync marks the source. The hourly mark also
-- selects a source that has never answered, was saved in Settings, or has not answered for a day.
-- read_claim holds the reader's id until read_claim_until. An answer stores only while its claim
-- is still live and settings_saves matches, and clears the debt only if read_marks did not move.
-- A Settings save leaves the claim in place and marks a follow-up if there is already work to do.
-- grant_owed_at marks access granted since the last read that covered the grant. A read claimed
-- after this mark can clear it. The grant alone starts no read.
-- answered_at records the latest answer GitHub gave, whether it supplied the notes, refused their
-- content, or refused App access. A person's sync whose mark is at or below answered_marks has an
-- answer covering its mark.
-- A read GitHub did not answer (a 5xx, a rate limit, a network failure, a deadline) leaves the
-- source owed, adds 1 to read_failures and sets read_retry_at, 1 minute after the first failed read
-- and doubling to an hour.
-- The backfill makes each enabled source with a null succeeded_at owed, as the release before
-- marks a source due, and takes answered_at from last_sync_at where a read was recorded; the hourly
-- mark also marks a source whose succeeded_at the release before set to null.
-- Nullable columns, and bigint columns whose constant default PostgreSQL stores in the catalog,
-- rewrite no row; the backfill updates one row per configured source. The trigger also covers
-- Settings writes from the release before, whose readers keep their own scheduler. An image
-- rollback leaves these columns and the trigger in place.
-- dispatch_reader can read these columns, since none holds a credential.
alter table architecture_sources
    add column read_owed_at timestamptz,
    add column grant_owed_at timestamptz,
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

create function public.architecture_source_settings_saved() returns trigger
    language plpgsql as $$
begin
    new.settings_saves := old.settings_saves + 1;
    new.answered_marks := 0;
    new.succeeded_at := null;
    new.failed_tree_sha := null;
    new.failed_tree_kind := null;
    new.failed_tree_build := null;
    new.failed_tree_at := null;
    new.read_retry_at := null;
    if old.read_owed_at is not null or old.read_claim_until > clock_timestamp() then
        new.read_owed_at := coalesce(old.read_owed_at, now());
        new.read_marks := old.read_marks + 1;
    end if;
    return new;
end
$$;

-- Both Settings upserts name created_by even on a same-branch, same-actor save.
-- Importers and mark writers update other columns.
create trigger architecture_source_settings_saved
    before update of created_by on public.architecture_sources
    for each row when (new.settings_saves = old.settings_saves)
    execute function public.architecture_source_settings_saved();

-- The previous push writer clears succeeded_at without marking a read. During a live read,
-- also record a newer mark so the result of the held read leaves the push owed.
create function public.architecture_source_legacy_push() returns trigger
    language plpgsql as $$
begin
    if old.read_claim_until > clock_timestamp() then
        new.read_owed_at := coalesce(old.read_owed_at, now());
        new.read_marks := old.read_marks + 1;
    end if;
    return new;
end
$$;

create trigger architecture_source_legacy_push
    before update of succeeded_at on public.architecture_sources
    for each row when (new.enabled and new.succeeded_at is null and new.read_claim is not null)
    execute function public.architecture_source_legacy_push();

do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (answered_at, answered_marks, grant_owed_at, read_claim, read_claim_until, read_failures, read_marks, read_owed_at,
    read_retry_at, settings_saves)
    on public.architecture_sources to dispatch_reader;
end
$$;
