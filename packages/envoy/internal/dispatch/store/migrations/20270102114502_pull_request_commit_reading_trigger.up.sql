-- 20270102114502_pull_request_commit_reading_trigger.up.sql: each write of an item keeps the two lists of its stored reading in one place.
set local lock_timeout = '1s';
create trigger pull_request_items_commit_reading
    before insert or update of own_inputs, commit_reading_head, commit_reading_base, commit_reading_version, commit_reading_keys, commit_reading_trailer_keys
    on public.pull_request_items for each row execute function public.pull_request_items_commit_reading();
