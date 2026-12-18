-- Rollback of the three migrations that partition text_trees (20261217203929, 20261217203930 and
-- 20261217203931, dispatch://INFRA-9244). Run it by hand in one transaction (psql -1), or ship it
-- as a forward migration with a revert of INFRA-9244: a build without the partition ensure cannot
-- store at a version no partition covers, so a revert must not ship alone.
--
-- It works in either state the partitioned table can be in:
--   - text_trees_legacy attached: it detaches it, drops the partitioned parent with its other
--     partitions, gives the legacy table and its key their old names, and drops the bound
--     20261217203929 added. The legacy table keeps its rows.
--   - text_trees_legacy gone, which retention does once its bound passes the legacy partition's
--     (a fresh database's first pass, production's after the next display-tree version raise), or
--     pending: it drops the partitioned parent with its partitions and makes text_trees again as
--     20261105121325 made it, empty.
-- The trees it drops are a cache: a reader shown no tree reads the markdown and stores the tree
-- again. In both states it then drops each standalone text_trees_legacy or text_trees_v<N> that a
-- retention pass left between its detach and its drop.
--
-- Its last statement deletes the three migrations' versions from schema_migrations, so the next
-- boot of a build that holds them partitions text_trees again. Run by hand, without it, that boot
-- would skip them, text_trees would stay a plain table and every partition ensure would fail
-- (42809). Shipped as a forward migration, the revert build holds none of the three files, and the
-- runner leaves a recorded version with no file as it is (pgmigrate's NoFile), so the same delete
-- is what lets a later roll forward run them again.
--
-- The DETACH and the DROP take ACCESS EXCLUSIVE on text_trees until the transaction ends.
do $$
declare leftover text;
begin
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
  for leftover in
    select c.relname from pg_class c
     where c.relnamespace = 'public'::regnamespace and c.relkind = 'r'
       and (c.relname = 'text_trees_legacy' or c.relname ~ '^text_trees_v[0-9]+$')
  loop
    execute format('drop table public.%I', leftover);
  end loop;
end $$;
delete from public.schema_migrations where version in (20261217203929, 20261217203930, 20261217203931);
