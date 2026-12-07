-- 20261203071000 creates artifact_version_counts and the function of the triggers 20261203071001
-- creates: it reads no existing row, refuses none and rewrites none. The table does not exist when
-- the census is taken, and an artifact with no row in it is a count not stored yet, which every
-- reader counts with count(*), so the count is 0.
select 0;
