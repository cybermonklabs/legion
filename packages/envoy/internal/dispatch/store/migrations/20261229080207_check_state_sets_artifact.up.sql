-- A changed document must find each check-state set that names it without scanning unrelated sets.
--
-- The build holds back each write to the table, for a moment: production had 12,833 rows in 12 MB there on
-- 30 December 2026.
-- A table of a million rows needs create index concurrently, in a file of its own.
set local lock_timeout = '500ms';
-- squawk-ignore require-concurrent-index-creation
create index check_state_sets_artifact
    on public.check_state_sets (check_artifact_id);
