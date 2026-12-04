-- 20261203150312 builds a single non-unique, partial concurrent index on comments: it refuses and
-- rewrites no row, reads no row inside a blocking table lock, and the pre-deploy census exempts it
-- from its table-size limit. Every column it indexes and tests exists already (anchor_artifact_id
-- since 20261203150208), so this census counts nothing.
select 0;
