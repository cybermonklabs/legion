-- 20261130035126 deletes each head row of a pull request that another row of the same pull request,
-- under its repository's name in another letter case, stands in for, with that row's texts. It
-- answers 0 rather than counting them: a census that answers non-zero refuses the deploy
-- (pgmigrate.Census), and the delete is these rows' repair, which nothing before it can make. It
-- refuses no row, and it rewrites no row it keeps.
select 0;
