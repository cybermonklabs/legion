-- Let a search's record name GET /api/v2/search as the address that asked.
--
-- The release before writes its four sources on, and its list of searches reads any source as text, so a rollback is an
-- image rollback that leaves the widened check in place, with the rows that name the new address.
--
-- Locks: ACCESS EXCLUSIVE on search_records until commit. The check is NOT VALID, so no row is read, and each stored row
-- met it in its narrower form.
set local lock_timeout = '500ms';

alter table public.search_records
    -- squawk-ignore ban-drop-constraint
    drop constraint search_records_source_check,
    add constraint search_records_source_check
        check (source in ('/api/v1/search', '/api/v1/search/results', '/api/v2/search-results', '/api/v2/search', 'answerer')) not valid;
