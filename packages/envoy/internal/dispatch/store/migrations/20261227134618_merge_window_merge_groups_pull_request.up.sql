-- pgmigrate:non-transactional
-- A changed pull request must find its rows of merge_window_merge_groups without reading the rest.
create index concurrently if not exists merge_window_merge_groups_pull_request
    on public.merge_window_merge_groups ((substring(head_ref from '^gh-readonly-queue/.*/pr-([1-9][0-9]*)-')));
