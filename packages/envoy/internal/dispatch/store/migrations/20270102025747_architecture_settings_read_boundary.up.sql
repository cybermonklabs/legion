-- A Settings save schedules the read at the next five-minute UTC boundary. Saves in the
-- same window share that read. Keep an earlier deadline and leave an already-due read due.
-- Previous server builds also use this trigger when they update an existing source.
create or replace function public.architecture_source_settings_saved() returns trigger
    language plpgsql as $$
declare
    boundary timestamptz;
begin
    new.settings_saves := old.settings_saves + 1;
    new.answered_marks := 0;
    new.succeeded_at := null;
    new.failed_tree_sha := null;
    new.failed_tree_kind := null;
    new.failed_tree_build := null;
    new.failed_tree_at := null;
    if new.enabled or old.read_owed_at is not null or old.read_claim_until > clock_timestamp() then
        boundary := date_bin('5 minutes', now(), timestamptz '2000-01-01 00:00:00+00') + interval '5 minutes';
        if old.read_owed_at is not null and old.read_retry_at > now() then
            new.read_retry_at := least(old.read_retry_at, boundary);
        elsif old.read_owed_at is null or old.read_claim_until > clock_timestamp() then
            new.read_retry_at := boundary;
        end if;
        new.read_owed_at := coalesce(old.read_owed_at, now());
        new.read_marks := old.read_marks + 1;
    end if;
    return new;
end
$$;
