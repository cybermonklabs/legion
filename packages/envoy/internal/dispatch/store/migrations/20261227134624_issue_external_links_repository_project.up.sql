-- The table holds less than 16 MB in production, so this build holds up its writers for a moment only. A concurrent
-- build waits for every older transaction of the database.
set local lock_timeout = '500ms';
-- Whether a hidden project names a repository must take one search of public.issue_external_links, however many rows name it.
-- squawk-ignore require-concurrent-index-creation
create index issue_external_links_repository_project
    on public.issue_external_links ((substring(lower(url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$')), (split_part(issue_key, '-', 1)))
    where substring(lower(url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') is not null;
