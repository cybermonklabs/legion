-- 20261210033017_meaning_codes_current_set.up.sql — registers the current vector set's meaning
-- codes (20261210033016), with the fill's progress at its start.
--
-- The row is meaning_codes_create_set's for the current set: the empty suffix, no set id, the
-- embeddings store, no identity, 1536 dimensions. A database whose embeddings holds no comment or
-- document window with a vector - a fresh database, a test template, the seed's database before
-- it writes its vectors - starts done: every vector it gains comes through the triggers. Any other
-- starts at the fill, paused, and requires a backup before it may run:
-- `update meaning_codes_sets set backup_ref = '<backup id and time>', paused = false where suffix = ''`
-- is the one statement that starts the first fill, and the check refuses it without backup_ref
-- (cmd/dispatch/README.md, "Meaning codes", has the operator's steps).
--
-- Why a migration of its own. The insert reads embeddings, which the census does not count (a
-- read takes ACCESS SHARE), but it is no catalog-only statement, and 20261210033016 is exempt from
-- the census's table limit only because every statement of it is. It comes after the triggers, so
-- a window vector written between the two migrations is coded by its trigger and counted here: the
-- row starts at the fill rather than done.
--
-- Census: the migration writes one row of meaning_codes_sets, which 20261210033016 created empty,
-- and reads one row of embeddings at most, so nothing can refuse or be rewritten.
insert into public.meaning_codes_sets (suffix, set_id, store, identity, dimension, phase, paused, requires_backup)
select '', null, 'embeddings', null, 1536, case when w.windows then 'fill' else 'done' end, w.windows, w.windows
  from (select exists (select 1 from public.embeddings e
                        where e.kind in ('comment_block', 'document_block') and e.embedding is not null) as windows) w;
