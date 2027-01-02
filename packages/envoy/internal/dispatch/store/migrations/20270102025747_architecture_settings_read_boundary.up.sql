-- A Settings save schedules the read at the next five-minute UTC boundary. Saves in the
-- same window share that read. Keep an earlier deadline and leave an already-due read due.
-- Both server versions use the trigger on updates. On insert the Settings writer owes
-- the source a read with its previous five-minute delay, which the trigger aligns.
create or replace function public.architecture_source_settings_saved() returns trigger
    language plpgsql as $$
declare
    saved_at timestamptz := clock_timestamp();
    boundary timestamptz := date_bin('5 minutes', saved_at, timestamptz '2000-01-01 00:00:00+00') + interval '5 minutes';
begin
    if tg_op = 'INSERT' then
        new.read_retry_at := boundary;
        return new;
    end if;
    new.settings_saves := old.settings_saves + 1;
    new.answered_marks := 0;
    new.succeeded_at := null;
    new.failed_tree_sha := null;
    new.failed_tree_kind := null;
    new.failed_tree_build := null;
    new.failed_tree_at := null;
    if new.enabled or old.read_owed_at is not null or old.read_claim_until > saved_at then
        if old.read_owed_at is not null and old.read_retry_at > saved_at then
            new.read_retry_at := least(old.read_retry_at, boundary);
        elsif old.read_owed_at is null or old.read_claim_until > saved_at then
            new.read_retry_at := boundary;
        end if;
        new.read_owed_at := coalesce(old.read_owed_at, now());
        new.read_marks := old.read_marks + 1;
    end if;
    return new;
end
$$;

create trigger architecture_source_settings_inserted
    before insert on public.architecture_sources
    for each row when (new.enabled and new.read_marks = 1 and new.read_retry_at = new.read_owed_at + interval '5 minutes')
    execute function public.architecture_source_settings_saved();
