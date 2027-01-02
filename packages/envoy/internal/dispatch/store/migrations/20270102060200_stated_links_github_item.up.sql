-- pgmigrate:non-transactional
-- Each settled pull request asks which issues link it, and must not read every link for that.
create index concurrently if not exists stated_links_github_item
    on public.stated_links ((substring(lower(to_id) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$')))
    where kind = 'has_address' and substring(lower(to_id) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$') is not null;
