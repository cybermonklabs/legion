-- Rollback of 20261221015120_text_trees_legacy_check (dispatch://INFRA-9244): it restores the schema
-- that stood before the bound, text_trees with no CHECK text_trees_legacy_versions, so a store at a
-- version at or above the bound lands again, and a later run of 20261221015120 adds the CHECK again
-- rather than failing on its name (42710).
--
-- It is the last of the three partitioning migrations' down files; a rollback runs
-- 20261221015122_text_trees_partitioned.down.sql and then
-- 20261221015121_text_trees_legacy_validate.down.sql before it. That first header gives the by-hand
-- command and says why no down file deletes a row of schema_migrations.
--
-- It drops the CHECK only where pg_constraint holds it on text_trees; elsewhere - partitioned, the
-- CHECK on the legacy partition, or gone - it changes nothing. Run by hand it then takes no lock on
-- text_trees; run as a revert's forward migration pgmigrate's first lock takes SHARE UPDATE
-- EXCLUSIVE on it, which no read or store waits on. The drop takes ACCESS EXCLUSIVE on text_trees
-- until the transaction ends.
do $$
begin
  if exists (select from pg_constraint
              where conrelid = 'public.text_trees'::regclass and conname = 'text_trees_legacy_versions') then
    alter table public.text_trees drop constraint text_trees_legacy_versions;
  end if;
end $$;
