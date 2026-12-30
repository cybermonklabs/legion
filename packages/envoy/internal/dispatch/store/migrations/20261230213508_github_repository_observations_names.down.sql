-- pgmigrate:non-transactional
drop index concurrently if exists public.github_repository_observations_names;
