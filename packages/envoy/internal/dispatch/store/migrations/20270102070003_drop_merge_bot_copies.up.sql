-- 20270102070003_drop_merge_bot_copies.up.sql
--
-- merge_bot_marks holds what merge_bot_judgements, merge_bot_outcome_claims and merge_bot_staging_claims hold, and the newest
-- read with entries in merge_bot_queue_reads is the merge queue that merge_window_queues holds: 20261229080701 copied the rows,
-- and its triggers copied each later write until 20270102070001 and 20270102070002. merge_bot_tree_claims has no other place.
--
-- It compares nothing. The changelog entry of its release has the query that does, to run before the upgrade.
--
-- It waits for no table, and the runner tries again where another transaction holds one of them.
--
-- No .down.sql: no release at or above the rollback floor uses the tables.
set local lock_timeout = '500ms';
lock table public.merge_bot_judgements, public.merge_bot_outcome_claims, public.merge_bot_staging_claims, public.merge_bot_tree_claims,
    public.merge_window_queues in access exclusive mode nowait;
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
-- legion-envoy-v76.1.0 stopped using merge_window_queues.
-- squawk-ignore ban-drop-table
drop table public.merge_window_queues;
-- squawk-ignore ban-drop-function
drop function public.merge_bot_mirror_marker();
-- squawk-ignore ban-drop-function
drop function public.merge_window_mirror_queue();
-- squawk-ignore ban-drop-function
drop function public.merge_window_queue_groups(jsonb);
