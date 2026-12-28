-- pgmigrate:non-transactional
-- Each read of a pull request's item asks which issues link it. A link names the item in many spellings, so the index
-- holds the item itself.
create index concurrently if not exists issue_external_links_item
    on public.issue_external_links (((regexp_match(lower(url), '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+)/([^/?#]+)/(?:issues|pull)/([1-9][0-9]*)(?:[/?#\s].*)?$'))[1] || '/' || regexp_replace((regexp_match(lower(url), '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+)/([^/?#]+)/(?:issues|pull)/([1-9][0-9]*)(?:[/?#\s].*)?$'))[2], '\.git$', '') || '#' || (regexp_match(lower(url), '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+)/([^/?#]+)/(?:issues|pull)/([1-9][0-9]*)(?:[/?#\s].*)?$'))[3]));
