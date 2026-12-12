-- Rolls back 20261210033017 by hand, before 20261210033016's rollback: meaning_codes_drop_set
-- removes the current set's triggers on embeddings first, then its functions, its three tables and
-- its registry row.
set local lock_timeout = '500ms';
select public.meaning_codes_drop_set('');
