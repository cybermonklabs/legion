-- 20261217050530_index_upkeep.down.sql
--
-- The rollback an operator runs by hand, with no process of the release that carries
-- 20261217050530 serving: the release before it reads none of what this drops. It loses the
-- record of the index upkeep: each index's baseline, so the next release that carries the
-- migration takes each index as first seen; each cycle's due time, what held it, whether it passed
-- its deadline and the count of cycles in a row that passed theirs; and the attribution of each
-- leftover of a rebuild, so an invalid <index>_ccnew or <index>_ccold a cut-short rebuild left
-- stays until an operator drops it with DROP INDEX CONCURRENTLY. It deletes the migration's
-- version row too, so the next boot of a release that carries it applies it again.
-- It is one statement, so the drops and the delete are one transaction however it is run.
do $$
begin
	drop table public.index_upkeep;
	drop table public.index_upkeep_tables;
	drop table public.index_upkeep_runs;
	drop table public.index_upkeep_cutoffs;
	drop table public.index_upkeep_freeze_vacuums;
	drop table public.index_upkeep_state;
	delete from public.schema_migrations where version = 20261217050530;
end $$;
