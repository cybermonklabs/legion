-- Rolls back 20261210033017 by hand, before 20261210033016's rollback.
delete from public.meaning_codes_sets where suffix = '';
