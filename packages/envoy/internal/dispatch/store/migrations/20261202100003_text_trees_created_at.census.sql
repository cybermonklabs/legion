-- The concurrent build of a non-unique index refuses and rewrites no row and does not block
-- ordinary writes. The census sees the original table, but the build runs on its replacement.
select 0;
