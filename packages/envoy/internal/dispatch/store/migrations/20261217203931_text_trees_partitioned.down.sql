-- Rollback of 20261217203931_text_trees_partitioned (dispatch://INFRA-9244): it restores the schema
-- that stood before the swap, the plain text_trees with M1's CHECK text_trees_legacy_versions as
-- 20261217203930 left it, validated. It is the first of the three partitioning migrations' down
-- files; a rollback runs this one, then 20261217203930_text_trees_legacy_validate.down.sql, which
-- makes the CHECK NOT VALID again, then 20261217203929_text_trees_legacy_check.down.sql, which drops
-- it. A revert of INFRA-9244 ships the three as forward migrations, in that order: a build without
-- the partition ensure cannot store at a version no partition covers, so a revert must not ship
-- alone, and the release before stores at a version M1's bound would refuse once a raise passed it.
--
-- First, before it touches text_trees, it reads M1's CHECK from text_trees_legacy, attached,
-- pending or left standalone, and drops every standalone text_trees_legacy or text_trees_v<N> - in
-- no pg_inherits row - that a retention pass left between its detach and its drop. A leftover
-- another session holds - an anti-wraparound autovacuum, which Postgres never cancels - makes the
-- file wait on that table alone, holding no lock on text_trees, so reads and stores of text_trees go
-- on meanwhile; the lock_timeout below ends the wait. A detached text_trees_legacy also keeps the
-- index name text_trees_version the new table's index takes.
--
-- Then it works in each state text_trees can be in:
--   - partitioned, text_trees_legacy attached: it detaches the legacy table, drops the partitioned
--     parent with its other partitions, and gives the legacy table and its key their old names. The
--     legacy table keeps its rows and M1's CHECK.
--   - partitioned, text_trees_legacy not attached - gone, which retention does once its bound
--     passes the legacy partition's (a fresh database's first pass, production's after the next
--     display-tree version raise), dropped above as a leftover, or pending: it drops the
--     partitioned parent with its partitions, makes text_trees again as 20261105121325 made it,
--     empty, and adds M1's CHECK, validated, with the expression it read from the legacy table, or,
--     where retention dropped that table, the bound M1 would add now: one above the highest version
--     of the parent's rows and of text_tree_builds. The new table holds no row, so the validation
--     reads none.
--   - plain (the file run a second time, or M1 committed and M2 or M3 failed): it touches nothing,
--     so the cache the build before keeps there stays and no statement locks text_trees.
-- The trees it drops are a cache: a reader shown no tree reads the markdown and stores the tree
-- again.
--
-- No down file of the three deletes a row of schema_migrations. As a revert's forward migrations
-- that is what keeps a process of this build that boots afterwards (a pod recreated during the
-- revert's roll, or a rollback of the revert) from running the three migrations again and
-- partitioning the table behind the revert's back: such a boot runs no migration and refuses to
-- start instead (store.CheckTextTreesPartitioned), naming the delete below.
--
-- By hand, run the three down files in that order and the delete of the three versions in one
-- transaction, from this directory, naming the database's URL after -d (libpq does not read a URL
-- from PGDATABASE), so the next boot of a build that holds them partitions text_trees again. psql 18
-- runs every -c and -f in order in one transaction under -1, and with ON_ERROR_STOP=1 rolls back all
-- of it on an error; the first -c bounds each lock wait at 5 s, as pgmigrate's own lock_timeout does
-- when a revert runs the files as forward migrations:
--   psql -1 -v ON_ERROR_STOP=1 -d "$DATABASE_URL" -c "set local lock_timeout = '5s'" -f 20261217203931_text_trees_partitioned.down.sql -f 20261217203930_text_trees_legacy_validate.down.sql -f 20261217203929_text_trees_legacy_check.down.sql -c "delete from public.schema_migrations where version in (20261217203929, 20261217203930, 20261217203931);"
-- After a revert ran the three files, the delete alone serves a rollback of the revert. Once a build
-- that holds the three migrations has partitioned the table again, a later redeploy of the revert
-- must run the three files again, by hand or as migrations of the revert under new versions, since
-- the revert's own migrations of them are recorded and do not run twice; on a plain table with no
-- CHECK none of them touches data or takes a lock, so running them again is safe.
--
-- The DETACH and the DROP take ACCESS EXCLUSIVE on text_trees until the transaction ends; a plain
-- text_trees is locked in no mode.
do $$
declare leftover text;
declare bound text;
begin
  select pg_get_constraintdef(c.oid) into bound from pg_constraint c
   where c.conrelid = to_regclass('public.text_trees_legacy') and c.conname = 'text_trees_legacy_versions';
  for leftover in
    select c.relname from pg_class c
     where c.relnamespace = 'public'::regnamespace and c.relkind = 'r'
       and (c.relname = 'text_trees_legacy' or c.relname ~ '^text_trees_v[0-9]+$')
       and not exists (select from pg_inherits i where i.inhrelid = c.oid)
  loop
    execute format('drop table public.%I', leftover);
  end loop;
  if (select relkind from pg_class where oid = 'public.text_trees'::regclass) = 'p' then
    if exists (select from pg_inherits
                where inhparent = 'public.text_trees'::regclass
                  and inhrelid = to_regclass('public.text_trees_legacy')
                  and not inhdetachpending) then
      alter table public.text_trees detach partition public.text_trees_legacy;
      drop table public.text_trees;
      alter table public.text_trees_legacy rename to text_trees;
      alter index public.text_trees_legacy_pkey rename to text_trees_pkey;
    else
      if bound is null then
        select format('CHECK (version < %s)', coalesce(greatest(
                 (select max(version) from public.text_trees),
                 (select max(version) from public.text_tree_builds)), 0) + 1)
          into bound;
      end if;
      drop table public.text_trees;
      create table public.text_trees (
          sum bytea not null,
          mode smallint not null,
          version integer not null,
          tree bytea not null,
          created_at timestamptz not null default now(),
          primary key (sum, mode, version)
      );
      create index text_trees_version on public.text_trees (version);
      execute format('alter table public.text_trees add constraint text_trees_legacy_versions %s', bound);
    end if;
  end if;
end $$;
