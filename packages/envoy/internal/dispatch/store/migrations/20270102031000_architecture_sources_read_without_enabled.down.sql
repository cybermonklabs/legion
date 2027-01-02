-- 20270102031000_architecture_sources_read_without_enabled.down.sql: the way back from the migration of the same version. Run it
-- while architecture_sources still has the column enabled.
set local lock_timeout = '500ms';

create or replace trigger architecture_source_legacy_push
    before update of succeeded_at on public.architecture_sources
    for each row when (new.enabled and new.succeeded_at is null and new.read_claim is not null)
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

delete from schema_migrations where version = 20270102031000;
