-- Rollback of the three migrations that partition text_trees (20261217203929, 20261217203930 and
-- 20261217203931, dispatch://INFRA-9244). A revert of INFRA-9244 ships it as a forward migration:
-- a build without the partition ensure cannot store at a version no partition covers, so a revert
-- must not ship alone.
--
-- First, before it touches text_trees, it drops every standalone text_trees_legacy or
-- text_trees_v<N> - in no pg_inherits row - that a retention pass left between its detach and its
-- drop. A leftover another session holds - an anti-wraparound autovacuum, which Postgres never
-- cancels - makes the file wait on that table alone, holding no lock on text_trees, so reads and
-- stores of text_trees go on meanwhile; the lock_timeout below ends the wait. A detached
-- text_trees_legacy also keeps the index name text_trees_version the new table's index takes.
--
-- Then it works in each state text_trees can be in:
--   - partitioned, text_trees_legacy attached: it detaches the legacy table, drops the partitioned
--     parent with its other partitions, and gives the legacy table and its key their old names. The
--     legacy table keeps its rows.
--   - partitioned, text_trees_legacy not attached - gone, which retention does once its bound
--     passes the legacy partition's (a fresh database's first pass, production's after the next
--     display-tree version raise), dropped above as a leftover, or pending: it drops the
--     partitioned parent with its partitions, and makes text_trees again as 20261105121325 made it,
--     empty.
--   - plain (the file run a second time, or M1 committed and M2 or M3 failed): it touches no data,
--     so the cache the build before keeps there stays.
-- Last, in every state, it drops the bound 20261217203929 added, text_trees_legacy_versions, only
-- where pg_constraint holds it on text_trees. On a plain table without it the file takes no lock on
-- text_trees, so a second run does not queue every read behind a long transaction.
-- The trees it drops are a cache: a reader shown no tree reads the markdown and stores the tree
-- again.
--
-- It leaves the three migrations' versions in schema_migrations. As a revert's forward migration
-- that is what keeps a process of this build that boots afterwards (a pod recreated during the
-- revert's roll, or a rollback of the revert) from running them again and partitioning the table
-- behind the revert's back: such a boot runs no migration and refuses to start instead
-- (store.CheckTextTreesPartitioned), naming the delete below.
--
-- By hand, run it and the delete of the three versions in one transaction, from this directory,
-- naming the database's URL after -d (libpq does not read a URL from PGDATABASE), so the next boot
-- of a build that holds them partitions text_trees again. psql 18 runs every -c and -f in order in
-- one transaction under -1, and with ON_ERROR_STOP=1 rolls back all of it on an error; the first -c
-- bounds each lock wait at 5 s, as pgmigrate's own lock_timeout does when a revert runs this file as
-- a forward migration:
--   psql -1 -v ON_ERROR_STOP=1 -d "$DATABASE_URL" -c "set local lock_timeout = '5s'" -f 20261217203931_text_trees_partitioned.down.sql -c "delete from public.schema_migrations where version in (20261217203929, 20261217203930, 20261217203931);"
-- After a revert ran this file, the delete alone serves a rollback of the revert. Once a build that
-- holds the three migrations has partitioned the table again, a later redeploy of the revert must
-- run this file again, by hand or as a migration of the revert under a new version, since the
-- revert's own migration of it is recorded and does not run twice; on a plain table it touches no
-- data and, without the bound, takes no lock, so running it again is safe.
--
-- The DETACH, the DROP and the drop of the bound take ACCESS EXCLUSIVE on text_trees until the
-- transaction ends; a plain text_trees without the bound is locked in no mode.
do $$
declare leftover text;
begin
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
    end if;
  end if;
  if exists (select from pg_constraint
              where conrelid = 'public.text_trees'::regclass and conname = 'text_trees_legacy_versions') then
    alter table public.text_trees drop constraint text_trees_legacy_versions;
  end if;
end $$;
