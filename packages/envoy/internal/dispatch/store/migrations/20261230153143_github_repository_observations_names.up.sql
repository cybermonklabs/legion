-- pgmigrate:non-transactional
-- Each count of a pull request asks for the names of its repository, and must not read every observation for that.
create index concurrently if not exists github_repository_observations_names
    on public.github_repository_observations using gin ((array[lower(repository), lower(previous_repository), lower(queried_repository)]))
    with (fastupdate = off);
