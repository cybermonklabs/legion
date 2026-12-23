-- 20261223090104_artifact_versions_authors_shape.down.sql
--
-- The rollback an operator runs by hand, once the image is rolled back past the release that
-- carries 20261223090104: the release before it writes only values the guard keeps. It drops the
-- trigger and the two functions, and deletes the version rows of 20261223090104 and of
-- 20261223090105_artifact_versions_authors_validated, which has no down file of its own: the next
-- boot of a release that carries them creates the guard again and reads again every version
-- written while the guard was gone.
drop trigger artifact_versions_authors_shape on artifact_versions;
drop function public.artifact_versions_authors_shape();
drop function public.artifact_versions_authors_refusal(jsonb);
delete from schema_migrations where version in (20261223090104, 20261223090105);
