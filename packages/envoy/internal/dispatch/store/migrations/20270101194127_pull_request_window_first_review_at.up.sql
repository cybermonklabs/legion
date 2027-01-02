-- Record the first submitted review separately from the window's current opinions, and whether
-- Dispatch has seen any approving or change-requesting review of the pull request, which it can know
-- without knowing when the first one was.
-- Existing rows have no known first submission, so first_review_at has no default;
-- 20270101194134_pull_request_window_review_seen_fill marks the reviews their stored decision shows.

alter table pull_request_window_facts
    add column first_review_at timestamptz,
    add column review_seen boolean not null default false;

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (first_review_at, review_seen) on pull_request_window_facts to dispatch_reader;
    end if;
end
$$;
