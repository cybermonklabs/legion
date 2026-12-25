-- Canonical repository identities prevent held reads from trusting bytes or authority cached through a renamed alias.
alter table github_snippet_files add column repository_name text;
alter table github_repository_visibility add column repository_name text;
