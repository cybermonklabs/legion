-- 20270102031000_architecture_sources_read_without_enabled.up.sql: the function that a save in Settings calls and the trigger of an
-- older build's push no longer read architecture_sources.enabled. The column holds true on each row: an older build sets it with
-- each save, and its default fills it where a build does not name it. So both act as before. The column stays for the builds that
-- still name it.
--
-- Lock, to the commit: SHARE ROW EXCLUSIVE on architecture_sources. Reads go on.
--
-- A rollback is an image rollback.
set local lock_timeout = '500ms';

create or replace trigger architecture_source_legacy_push
    before update of succeeded_at on public.architecture_sources
    for each row when (new.succeeded_at is null and new.read_claim is not null)
    execute function public.architecture_source_legacy_push();

create or replace function public.architecture_source_settings_saved() returns trigger
    language plpgsql as $$
begin
    new.settings_saves := old.settings_saves + 1;
    new.answered_marks := 0;
    new.succeeded_at := null;
    new.failed_tree_sha := null;
    new.failed_tree_kind := null;
    new.failed_tree_build := null;
    new.failed_tree_at := null;
    if old.read_owed_at is not null and old.read_retry_at > now() then
        new.read_retry_at := least(old.read_retry_at, now() + interval '5 minutes');
    elsif old.read_owed_at is null or old.read_claim_until > clock_timestamp() then
        new.read_retry_at := now() + interval '5 minutes';
    end if;
    new.read_owed_at := coalesce(old.read_owed_at, now());
    new.read_marks := old.read_marks + 1;
    return new;
end
$$;
