-- Rollback of 20261221081301_text_trees_legacy_validate (dispatch://INFRA-9244): it restores the
-- schema that stood before the validation, M1's CHECK text_trees_legacy_versions on the plain
-- text_trees NOT VALID again. Postgres cannot take back a validation, so it drops the CHECK and adds
-- it again NOT VALID, with its name and the bound N that pg_get_constraintdef reads as
-- CHECK ((version < N)), in the one transaction of this DO block: a change of the catalog that reads
-- no row. From then on the CHECK holds for every new row, as M1 left it. A CHECK that reads another
-- way raises an exception and changes nothing. The bound goes through an integer variable because
-- the migration runner's large-table guard reads format's %s only where it stands for an integer
-- variable (store/README.md, "Migration guardrails"), and refuses any other at any size.
--
-- It is the second of the three partitioning migrations' down files; a rollback runs
-- 20261221081302_text_trees_partitioned.down.sql before it and
-- 20261221081300_text_trees_legacy_check.down.sql after it. That header gives the by-hand command
-- and says why no down file deletes a row of schema_migrations.
--
-- Where text_trees holds no validated CHECK of that name - partitioned, its CHECK on the legacy
-- partition, NOT VALID already, or gone - it changes nothing. Run by hand it then takes no lock on
-- text_trees; run as a revert's forward migration pgmigrate's first lock takes SHARE UPDATE
-- EXCLUSIVE on it, which no read or store waits on. Otherwise the drop and the add take ACCESS
-- EXCLUSIVE on text_trees until the transaction ends.
do $$
declare checked text;
  h integer;
begin
  select pg_get_constraintdef(oid) into checked from pg_constraint
   where conrelid = 'public.text_trees'::regclass and conname = 'text_trees_legacy_versions' and convalidated;
  if checked is not null then
    h := (regexp_match(checked, '^CHECK \(\(version < (\d+)\)\)$'))[1];
    if h is null then raise exception 'text_trees_legacy_versions reads %, not CHECK ((version < N))', checked; end if;
    alter table public.text_trees drop constraint text_trees_legacy_versions;
    execute format('alter table public.text_trees add constraint text_trees_legacy_versions check (version < %s) not valid', h);
  end if;
end $$;
