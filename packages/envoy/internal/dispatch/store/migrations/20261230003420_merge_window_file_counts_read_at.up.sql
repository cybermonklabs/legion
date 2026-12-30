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
    if old.file_counts_read_at is not distinct from new.file_counts_read_at then
        new.file_counts_read_at := null;
    end if;
    return new;
end;
$$;

create trigger merge_window_clear_file_count_date
before update of changed_files, additions, deletions on pull_request_window_facts
for each row execute function merge_window_clear_file_count_date();
