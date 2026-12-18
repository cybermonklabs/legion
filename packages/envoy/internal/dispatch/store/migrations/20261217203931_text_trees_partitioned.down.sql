-- Rollback of the three migrations that partition text_trees (20261217203929, 20261217203930 and
-- 20261217203931, dispatch://INFRA-9244). A revert of INFRA-9244 ships it as a forward migration:
-- a build without the partition ensure cannot store at a version no partition covers, so a revert
-- must not ship alone.
--
-- It works in each state text_trees can be in:
--   - text_trees_legacy attached: it detaches it, drops the partitioned parent with its other
--     partitions, gives the legacy table and its key their old names, and drops the bound
--     20261217203929 added. The legacy table keeps its rows.
--   - text_trees_legacy not attached - gone, which retention does once its bound passes the legacy
--     partition's (a fresh database's first pass, production's after the next display-tree version
--     raise), detached and not yet dropped, or pending: it drops the partitioned parent with its
--     partitions, then every standalone table a retention pass left, and then makes text_trees again
--     as 20261105121325 made it, empty. A detached text_trees_legacy keeps the index name
--     text_trees_version the new table's index takes, so it goes first.
--   - text_trees still a plain table (the file run a second time, or M1 committed and M2 or M3
--     failed): it drops only the bound 20261217203929 added, if it is there, and touches no data, so
--     the cache the build before keeps there stays.
-- The trees it drops are a cache: a reader shown no tree reads the markdown and stores the tree
-- again. With a partitioned text_trees it drops each standalone text_trees_legacy or
-- text_trees_v<N> that a retention pass left between its detach and its drop.
--
-- It leaves the three migrations' versions in schema_migrations. As a revert's forward migration
-- that is what keeps a process of this build that boots afterwards (a pod recreated during the
-- revert's roll, or a rollback of the revert) from running them again and partitioning the table
-- behind the revert's back: such a boot runs no migration and refuses to start instead
-- (store.CheckTextTreesPartitioned), naming the delete below.
--
-- By hand, run it and the delete of the three versions in one transaction, from this directory,
-- naming the database's URL after -d (libpq does not read a URL from PGDATABASE), so the next boot
-- of a build that holds them partitions text_trees again (psql 18 wraps every -f and -c in one
-- transaction under -1, and with ON_ERROR_STOP=1 rolls back all of it on an error):
--   psql -1 -v ON_ERROR_STOP=1 -d "$DATABASE_URL" -f 20261217203931_text_trees_partitioned.down.sql -c "delete from public.schema_migrations where version in (20261217203929, 20261217203930, 20261217203931);"
-- After a revert ran this file, the delete alone serves a rollback of the revert. Once a build that
-- holds the three migrations has partitioned the table again, a later redeploy of the revert must
-- run this file again, by hand or as a migration of the revert under a new version, since the
-- revert's own migration of it is recorded and does not run twice; on a plain table it touches no
-- data, so running it again is safe.
--
-- The DETACH and the DROP take ACCESS EXCLUSIVE on text_trees until the transaction ends.
do $$
declare leftover text;
begin
  if (select relkind from pg_class where oid = 'public.text_trees'::regclass) is distinct from 'p' then
    alter table public.text_trees drop constraint if exists text_trees_legacy_versions;
    return;
  end if;
  if exists (select from pg_inherits
              where inhparent = 'public.text_trees'::regclass
                and inhrelid = to_regclass('public.text_trees_legacy')
                and not inhdetachpending) then
    alter table public.text_trees detach partition public.text_trees_legacy;
    drop table public.text_trees;
    alter table public.text_trees_legacy rename to text_trees;
    alter index public.text_trees_legacy_pkey rename to text_trees_pkey;
    alter table public.text_trees drop constraint if exists text_trees_legacy_versions;
  else
    drop table public.text_trees;
  end if;
  for leftover in
    select c.relname from pg_class c
     where c.relnamespace = 'public'::regnamespace and c.relkind = 'r'
       and (c.relname = 'text_trees_legacy' or c.relname ~ '^text_trees_v[0-9]+$')
  loop
    execute format('drop table public.%I', leftover);
  end loop;
  if to_regclass('public.text_trees') is null then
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
end $$;
