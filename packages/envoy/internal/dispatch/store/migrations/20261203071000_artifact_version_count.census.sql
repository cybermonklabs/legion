-- 20261203071000 adds a nullable integer column artifacts.version_count with no default and
-- installs triggers on artifacts and artifact_versions that run only on later writes: it refuses
-- and rewrites no existing row.
select 0;
