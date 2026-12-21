-- 20261221080642_index_upkeep.down.sql
--
-- The rollback an operator runs by hand, with no process of the release that carries
-- 20261221080642 serving: the release before it reads none of what this drops. It loses the
-- record of the index upkeep: each index's baseline and horizon, so the next release that carries
-- the migration takes each index as first seen; each cycle's due time and what held it; each
-- pending want; and the start of each rebuild and cleanup whose end is not decided. An invalid
-- <index>_ccnew or <index>_ccold a cut-short rebuild left is found again from the catalog alone, by
-- the next release that carries the migration or by an operator with DROP INDEX CONCURRENTLY. It
-- deletes the migration's version row too, so the next boot of a release that carries it applies it
-- again.
-- It is one statement, so the drops and the delete are one transaction however it is run.
do $$
begin
	drop table public.index_upkeep;
	drop table public.index_upkeep_tables;
	drop table public.index_upkeep_wants;
	drop table public.index_upkeep_state;
	delete from public.schema_migrations where version = 20261221080642;
end $$;
