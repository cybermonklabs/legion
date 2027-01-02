-- 20270102030001_drop_merge_bot_claim_tables.up.sql
--
-- merge_bot_marks holds what merge_bot_judgements, merge_bot_outcome_claims and merge_bot_staging_claims hold:
-- 20261229080701 copied their rows, and its triggers copied each later write. This ends the copying and drops the three,
-- and merge_bot_tree_claims, which has no other place.
--
-- It compares nothing. The changelog entry of its release has the query that does, to run before the upgrade.
--
-- The drop of the trigger takes ACCESS EXCLUSIVE on merge_bot_marks, for a catalog-only change. At each try the migration
-- first waits 500 ms at most for that table alone, and then does not wait for the tables that go. So a read or write of a
-- mark queues behind it for 500 ms at most, and the runner tries again where another transaction holds one of them.
--
-- No .down.sql: no release at or above the rollback floor uses the tables.
set local lock_timeout = '500ms';
lock table public.merge_bot_marks in access exclusive mode;
lock table public.merge_bot_judgements, public.merge_bot_outcome_claims, public.merge_bot_staging_claims,
    public.merge_bot_tree_claims in access exclusive mode nowait;
drop trigger merge_bot_marks_mirror on public.merge_bot_marks;
-- legion-envoy-v76.1.0 stopped using merge_bot_judgements.
-- squawk-ignore ban-drop-table
drop table public.merge_bot_judgements;
-- legion-envoy-v76.1.0 stopped using merge_bot_outcome_claims.
-- squawk-ignore ban-drop-table
drop table public.merge_bot_outcome_claims;
-- legion-envoy-v76.1.0 stopped using merge_bot_staging_claims.
-- squawk-ignore ban-drop-table
drop table public.merge_bot_staging_claims;
-- legion-envoy-v40.29.0 stopped using merge_bot_tree_claims.
-- squawk-ignore ban-drop-table
drop table public.merge_bot_tree_claims;
-- squawk-ignore ban-drop-function
drop function public.merge_bot_mirror_mark();
-- squawk-ignore ban-drop-function
drop function public.merge_bot_mirror_marker();
