-- Rollback of 20261221081302_text_trees_partitioned (dispatch://INFRA-9244): it restores the schema
-- that stood before the swap, the plain text_trees with M1's CHECK text_trees_legacy_versions as
-- 20261221081301 left it, validated. It is the first of the three partitioning migrations' down
-- files; a rollback runs this one, then 20261221081301_text_trees_legacy_validate.down.sql, which
-- makes the CHECK NOT VALID again, then 20261221081300_text_trees_legacy_check.down.sql, which drops
-- it. A revert of INFRA-9244 keeps the three up files - pgmigrate's edit check refuses a head that
-- drops a landed version ("keep the file") - and ships one forward migration, above every other,
-- whose text is the three down files in that order, not one migration per file: pgmigrate applies a
-- migration and records its version in one transaction, so one migration takes back all of the
-- rollback or none, where several could stop part-way or be ordered wrong (a
-- store.CheckTextTreesPartitioned refusal below would then send the operator here). A revert must
-- ship, not an image rollback alone: a build without the partition ensure cannot store at a version
-- no partition covers, and the release before this one stores at a version M1's bound would refuse
-- once a raise passed it.
--
-- First, before it touches text_trees, it reads M1's CHECK from text_trees_legacy, attached,
-- pending or left standalone, as its bound N in CHECK ((version < N)), and raises an exception,
-- changing nothing, where that CHECK reads another way. The bound goes through an integer variable
-- because the migration runner's large-table guard reads format's %s only where it stands for an
-- integer variable (store/README.md, "Migration guardrails"), and refuses any other at any size.
-- Then it drops every standalone text_trees_legacy or text_trees_v<N> - in no pg_inherits row -
-- that a retention pass left between its detach and its drop. A leftover another session holds -
-- an anti-wraparound autovacuum, which Postgres never cancels - makes the file wait on that table
-- alone, holding no lock on text_trees, so reads and stores of text_trees go on meanwhile; the
-- lock_timeout below ends the wait. A detached text_trees_legacy also keeps the index name
-- text_trees_version the new table's index takes.
--
-- Then it works in each state text_trees can be in:
--   - partitioned, text_trees_legacy attached: it detaches the legacy table, drops the partitioned
--     parent with its other partitions, and gives the legacy table and its key their old names. The
--     legacy table keeps its rows and M1's CHECK.
--   - partitioned, text_trees_legacy not attached - gone, which retention does once its bound
--     passes the legacy partition's (a fresh database's first pass, production's after the next
--     display-tree version raise), dropped above as a leftover, or pending: it drops the
--     partitioned parent with its partitions, makes text_trees again as 20261105121325 made it,
--     empty, and adds M1's CHECK with the bound it read from the legacy table, NOT VALID where that
--     CHECK was, or, where retention dropped that table, validated with the bound M1 would add now:
--     one above the highest version of the parent's rows and of text_tree_builds. The new table
--     holds no row, so the validation reads none.
--   - plain (the file run a second time, or M1 committed and M2 or M3 failed): it touches nothing,
--     so the cache the build before keeps there stays. Run by hand it takes no lock on text_trees;
--     run as a revert's forward migration pgmigrate's first lock takes SHARE UPDATE EXCLUSIVE on it,
--     which no read or store waits on.
-- The trees it drops are a cache: a reader shown no tree reads the markdown and stores the tree
-- again.
--
-- No down file of the three deletes a row of schema_migrations. That keeps a process of a build
-- that holds the three migrations, booting afterwards (a pod of this build recreated during a
-- revert's roll, a rollback of the revert, or the revert build itself, which keeps the three up
-- files), from running them again and partitioning the table behind the revert's back: the revert
-- build runs nothing, and this build refuses to start instead (store.CheckTextTreesPartitioned),
-- which prints the command below.
--
-- When a build that holds the three migrations is the deployment's target - its boot refuses after
-- a revert, or after a rollback by hand that ran some of these files - run the three down files in
-- that order and then the delete of the three versions, in one transaction, from this directory,
-- naming the database's URL after -d (libpq does not read a URL from PGDATABASE), so that build's
-- next boot partitions text_trees again. Each file changes nothing the ones before it took back, so
-- this serves whichever of them already ran; it is the command store.CheckTextTreesPartitioned
-- prints (store.TextTreesRecoveryCommand). psql 18 runs every -c and -f in order in one
-- transaction under -1, and with ON_ERROR_STOP=1 rolls back all of it on an error; the first -c
-- bounds each lock wait at 5 s, as pgmigrate's own lock_timeout does when a revert runs the
-- rollback as a forward migration:
--   psql -1 -v ON_ERROR_STOP=1 -d "$DATABASE_URL" -c "set local lock_timeout = '5s'" -f 20261221081302_text_trees_partitioned.down.sql -f 20261221081301_text_trees_legacy_validate.down.sql -f 20261221081300_text_trees_legacy_check.down.sql -c "delete from public.schema_migrations where version in (20261221081300, 20261221081301, 20261221081302);"
-- The command, with its delete, is only for when this build is the deployment's target, which is
-- when its boot refuses and prints it; pods of the revert may still serve while it rolls out. Never
-- run it while a revert build is the target: the revert keeps the three up files, so after the
-- delete the revert build's next boot runs them again and partitions text_trees under a build that
-- cannot make a partition for a new version.
-- Once this build has partitioned the table again, a later redeploy of the revert runs the three
-- down files in that order without the delete: by hand, the command above without its last -c, or
-- as a forward migration of the revert under a new version, since the revert's own migration is
-- recorded and does not run twice. On a plain table with no CHECK none of the files touches data,
-- so running them again is safe.
--
-- The DETACH and the DROP take ACCESS EXCLUSIVE on text_trees until the transaction ends. Run by
-- hand over a plain text_trees it takes no lock on it; run as a forward migration pgmigrate's first
-- lock takes SHARE UPDATE EXCLUSIVE, which no read or store waits on.
do $$
declare leftover text;
  checked text;
  parts text[];
  h integer;
  validated boolean := true;
begin
  select pg_get_constraintdef(c.oid) into checked from pg_constraint c
   where c.conrelid = to_regclass('public.text_trees_legacy') and c.conname = 'text_trees_legacy_versions';
  if checked is not null then
    parts := regexp_match(checked, '^CHECK \(\(version < (\d+)\)\)( NOT VALID)?$');
    if parts is null then raise exception 'text_trees_legacy_versions reads %, not CHECK ((version < N))', checked; end if;
    h := parts[1];
    validated := parts[2] is null;
  end if;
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
      if h is null then
        select coalesce(greatest(
                 (select max(version) from public.text_trees),
                 (select max(version) from public.text_tree_builds)), 0) + 1
          into h;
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
      if validated then
        execute format('alter table public.text_trees add constraint text_trees_legacy_versions check (version < %s)', h);
      else
        execute format('alter table public.text_trees add constraint text_trees_legacy_versions check (version < %s) not valid', h);
      end if;
    end if;
  end if;
end $$;
