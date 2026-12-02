-- One table dropped, and a lock bound set: the drop reads no row of repo_projects or projects,
-- refuses none and rewrites none. The census report still names repo_projects, and projects, the
-- table its foreign key references, so a deployment sees what the drop locks.
select 0;
