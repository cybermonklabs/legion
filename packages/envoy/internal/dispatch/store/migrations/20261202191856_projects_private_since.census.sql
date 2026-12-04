-- 20261202191856 adds projects.private_since, nullable with no default, writes it on each project
-- that is closing or private, and creates a function and a trigger that run only on later writes.
-- It refuses no row, and the rows it writes take a value of the new column, which no reader had,
-- so it changes no value any reader had before it and the census counts nothing. It cannot name
-- private_since, which does not exist when the census is taken, nor closing_since, which
-- 20261128213825_projects_closing_since adds in the same release.
select 0;
