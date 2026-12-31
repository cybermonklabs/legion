-- Track when Dispatch observed the file counts so a base invalidation can make older
-- counts replaceable. A count write without a new timestamp clears the old one
-- when the head or counts change.

alter table pull_request_window_facts add column file_counts_read_at timestamptz;

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (file_counts_read_at) on pull_request_window_facts to dispatch_reader;
    end if;
end
$$;

create function merge_window_clear_file_count_date() returns trigger language plpgsql as $$
begin
    if old.file_counts_read_at is not distinct from new.file_counts_read_at
        and (old.head_sha, old.changed_files, old.additions, old.deletions)
            is distinct from (new.head_sha, new.changed_files, new.additions, new.deletions) then
        new.file_counts_read_at := null;
    end if;
    return new;
end;
$$;

create trigger merge_window_clear_file_count_date
before update of changed_files, additions, deletions on pull_request_window_facts
for each row execute function merge_window_clear_file_count_date();
