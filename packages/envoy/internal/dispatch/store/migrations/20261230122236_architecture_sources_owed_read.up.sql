-- The read GitHub owes an architecture source, held on its row, so that only this state starts a
-- read of GitHub (architecture.Importer). read_owed_at is the now() of the first mark no read has
-- served yet, and null while no read is owed; read_marks counts the marks ever written. A push,
-- a person's sync and a save in Settings mark the source. The hourly mark also selects a source
-- that has never answered, whose succeeded_at the release before set to null, or that has not
-- answered for a day, unless its last read refused its notes at the tree it read while the push
-- intake's hold is live.
-- read_claim holds the reader's id until read_claim_until. An answer stores only while its claim
-- is still live and settings_saves matches, and clears the debt only if read_marks did not move.
-- A Settings save leaves the claim in place, so the read it fences stores nothing, and marks the
-- source, turned on, for the read after it. That read waits until 5 minutes after the first save no
-- read has served yet: a save of a source owed nothing, or during a read, which it fences, holds
-- the read 5 minutes, and a later save keeps the earlier time, so saves within 5 minutes of that
-- first save share one read, as the release before reads a saved source at its next pass, at most
-- 5 minutes after its last pass. A save leaves a source owed a read due at once (a push, a person's
-- sync) due at once, and shortens a backoff to at most 5 minutes. The Settings PUT holds the first
-- read of a new source the same 5 minutes.
-- grant_owed_at marks access granted since the last read that covered the grant. A read claimed
-- after this mark can clear it. The grant alone starts a read only of a source whose last answer
-- refused the App's access, 5 minutes or more after that answer.
-- answered_at records the latest answer GitHub gave, whether it supplied the notes, refused their
-- content, or refused App access. A person's sync whose mark is at or below answered_marks has an
-- answer covering its mark. last_error_class names the GitHub App error that last_error holds
-- (no_app_key, no_installation, installation_suspended, no_contents_read, no_branch or
-- repository_unreadable), or is null: a person's sync that an answer from another process covers
-- returns that error, as the process that read returns it, so the API answers the same code. A
-- write of the release before leaves last_error_class as it was, so that sync takes the class only
-- where answered_at equals last_sync_at, the mark of an answer this release wrote.
-- A read GitHub did not answer (a 5xx, a rate limit, a network failure, a deadline) leaves the
-- source owed, adds 1 to read_failures and sets read_retry_at, 15 minutes after the first failed
-- read, then 30 minutes, then each hour. A push clears read_retry_at, so the source is due at once.
-- Such a read also keeps in read_parts the trees and blobs it got (a tree at a commit and a blob
-- never change), and the next read in any process takes them from there: it asks GitHub for the
-- head, the part that failed and the parts not yet read, never again for a part it holds. Each
-- answer clears read_parts.
-- The backfill makes owed each enabled source the release before reads at its next pass: one with a
-- null succeeded_at, as the release before marks a source due; one with a null last_sync_at, as a
-- save in Settings of the release before leaves it, so that a save after the upgrade shares the
-- read that save is owed; and one whose last read failed (last_error). The release before reads
-- that last kind at each pass, except a source whose notes the last read refused (failed_tree_at
-- equal to last_sync_at) while its push intake's hold (delivery.PushIntakeHold(), the duty hold
-- 'delivery-intake-delivery-events') is live: it reads that one only on a push, a save or a
-- person's sync, so the backfill owes it nothing while that hold is live, and owes it a read when
-- no live hold is there. The release before records failed_tree_at only for such a refusal, and
-- coalesce keeps a failure with no failed_tree_at owed. Each such source is due 5 minutes after
-- its last read (5 minutes after the migration for one with no last read recorded), and at once
-- where that time has passed, since the release before reads it at its next pass, at most 5
-- minutes after the pass before: a grant or the claim each minute reads it no sooner, and a push
-- makes it due at once. It takes answered_at from last_sync_at where a read was recorded; the
-- hourly mark also marks a source whose succeeded_at the release before set to null.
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
    add column settings_saves bigint not null default 0,
    add column last_error_class text,
    add column read_parts jsonb;
update architecture_sources
set read_owed_at = now(),
    read_retry_at = case when coalesce(last_sync_at, now()) + interval '5 minutes' > now()
        then coalesce(last_sync_at, now()) + interval '5 minutes' end
where enabled and (succeeded_at is null or last_sync_at is null or (last_error is not null and not (coalesce(failed_tree_at = last_sync_at, false)
    and exists (select 1 from duty_holds where name = 'delivery-intake-delivery-events' and expires_at > now()))));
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
    if new.enabled or old.read_owed_at is not null or old.read_claim_until > clock_timestamp() then
        if old.read_owed_at is not null and old.read_retry_at > now() then
            new.read_retry_at := least(old.read_retry_at, now() + interval '5 minutes');
        elsif old.read_owed_at is null or old.read_claim_until > clock_timestamp() then
            new.read_retry_at := now() + interval '5 minutes';
        end if;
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
  grant select (answered_at, answered_marks, grant_owed_at, last_error_class, read_claim, read_claim_until, read_failures,
    read_marks, read_owed_at, read_parts, read_retry_at, settings_saves)
    on public.architecture_sources to dispatch_reader;
end
$$;
