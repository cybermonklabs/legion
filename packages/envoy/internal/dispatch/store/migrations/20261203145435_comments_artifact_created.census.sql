-- 20261203145435 builds a single non-unique, partial concurrent index on comments: it refuses and
-- rewrites no row, reads no row inside a blocking table lock, and the pre-deploy census exempts it
-- from its table-size limit. Every column it indexes and tests exists already, so this census
-- counts nothing.
select 0;
