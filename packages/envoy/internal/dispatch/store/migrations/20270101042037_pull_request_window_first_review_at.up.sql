-- Record the first submitted review separately from the window's current opinions.
-- Existing rows have no known first submission, so this column has no default.

alter table pull_request_window_facts add column first_review_at timestamptz;

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (first_review_at) on pull_request_window_facts to dispatch_reader;
    end if;
end
$$;
