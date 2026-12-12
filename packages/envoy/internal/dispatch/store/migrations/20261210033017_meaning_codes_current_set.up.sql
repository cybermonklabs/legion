-- 20261210033017_meaning_codes_current_set.up.sql — makes and registers the current vector set's
-- meaning codes, with the fill's progress at its start.
--
-- The current set is the vectors of embeddings: the empty suffix, no set id, no identity, 1536
-- dimensions. meaning_codes_create_set (20261210033016) makes it as it makes every set:
-- meaning_codes_comment, meaning_codes_document and meaning_halfvecs, the set's write and trigger
-- functions, its four statement triggers on embeddings, and its row of meaning_codes_sets. A
-- database whose embeddings holds no comment or document window with a vector - a fresh database,
-- a test template, the seed's database before it writes its vectors - starts done: every vector it
-- gains comes through the triggers. Any other starts at the fill, paused, and requires a backup
-- before it may run:
-- `update meaning_codes_sets set backup_ref = '<backup id and time>', paused = false where suffix = ''`
-- is the one statement that starts the first fill, and the check refuses it without backup_ref
-- (store's README.md, "Meaning codes", has the operator's steps).
--
-- What it locks. Each create trigger takes SHARE ROW EXCLUSIVE on embeddings until the commit: a
-- read waits for nothing, a write of embeddings waits for the migration. The function reads
-- embeddings for a window vector after it creates the triggers, under that lock, so a vector
-- written before the migration is counted (the row starts at the fill) and one written after it is
-- coded by its trigger. The lock_timeout below keeps writers of embeddings from queueing behind
-- the migration's lock request for longer than half a second; pgmigrate applies the migration
-- again after a lock timeout.
--
-- The lock table below takes that lock in the migration's own text, so pgmigrate's first lock
-- (FirstLockTables), which reads no function body, takes embeddings before the call, and the call
-- never queues behind a routine autovacuum of it.
set local lock_timeout = '500ms';

lock table public.embeddings in share row exclusive mode;

select public.meaning_codes_create_set('', null, 'embeddings', null, 1536);
