-- 20261203071001 creates the two statement triggers on artifact_versions that keep
-- artifact_version_counts, which run only on later writes: it reads no existing row, refuses none
-- and rewrites none. An artifact whose versions were all written before the triggers existed has
-- no row until a version write stores one or the boot fill (store.FillVersionCounts) does.
select 0;
