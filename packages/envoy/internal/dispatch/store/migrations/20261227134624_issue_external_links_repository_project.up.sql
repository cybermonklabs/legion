-- pgmigrate:non-transactional
-- Whether a hidden project names a repository must take one search of public.issue_external_links, however many rows name it.
create index concurrently if not exists issue_external_links_repository_project
    on public.issue_external_links ((substring(lower(url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$')), (split_part(issue_key, '-', 1)))
    where substring(lower(url) from '^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#\s]+)(?:[/?#\s].*)?$') is not null;
