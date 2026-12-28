-- The table holds less than 16 MB in production, so this build holds up its writers for a moment only. A concurrent
-- build waits for every older transaction of the database.
set local lock_timeout = '500ms';
-- Each settled pull request asks which issues link it, and must not read every link for that.
-- squawk-ignore require-concurrent-index-creation
create index issue_external_links_item
    on public.issue_external_links ((substring(lower(url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$')))
    where substring(lower(url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null;
