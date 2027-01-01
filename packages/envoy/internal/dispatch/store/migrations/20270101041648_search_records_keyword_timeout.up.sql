-- 20270101041648_search_records_keyword_timeout.up.sql
--
-- A search record's degraded takes keyword_timeout: the search's keyword read ran out of time, and the search answered
-- the hits that it found by meaning alone.
--
-- Locks. The change takes ACCESS EXCLUSIVE on search_records until commit. It reads no row, because the check stays not
-- valid, as 20261223070200 added it: each stored row met the check before, and the new check takes one value more. Each
-- search stores its record here and waits behind the change, so the wait for the lock ends after half a second: the
-- runner then tries again. It touches no other table.
--
-- The release before stores no such record and reads degraded as text, so a rollback is an image rollback.
set local lock_timeout = '500ms';

alter table public.search_records
  -- squawk-ignore ban-drop-constraint
  drop constraint search_records_degraded_check,
  add constraint search_records_degraded_check
    check (degraded in ('embedder_unavailable', 'meaning_timeout', 'keyword_timeout', 'indexes_building', 'meaning_partial')) not valid;
