-- 20261216070040_drop_merge_bot.up.sql — drop what the merge bot added to the schema.
--
-- Dispatch has no merge bot: GitHub's merge queue groups, tests and merges pull requests. The
-- release before this one stopped reading and writing every object below, and this migration
-- ships only once that release serves every Dispatch process, so no running build reads what it
-- drops (expand then contract, cmd/dispatch/README.md, "Database migrations").
--
-- It drops:
--   - the bot's fifteen tables, from 20261207200400 to 20261212234352, with their indexes, their
--     foreign keys (merge_bot_staging_prefixes into merge_bot_stagings) and their two triggers;
--   - the two trigger functions those triggers called;
--   - merge_window_judgements, the sequence the merge window numbered the bot's judgements from;
--   - server_process_mergeable_barriers, each print process's mergeability cutoff
--     (20261210080924);
--   - pull_request_window_facts' affirmative MERGEABLE pair (20261207204505) and its read time
--     (20261210061216). The CONFLICTING pair the window refuses on stays.
--
-- No `if exists`: each object's migration creates it unconditionally, so every database that
-- records those versions holds it, and `if exists` would pass over a schema that is not the one
-- this expects.
--
-- Locks: each bot table and the barrier table take ACCESS EXCLUSIVE, which nothing waits on
-- since no build reads them. The column drop takes ACCESS EXCLUSIVE on pull_request_window_facts,
-- which the merge window reads and writes; it is last, so the transaction holds that lock only
-- for the instant the drop updates the catalog (a column drop rewrites no row), within the
-- runner's five-second lock timeout and its retries.
--
-- Rollback: a build from before the bot's removal names these objects with every bot mode off
-- too. Its registry's admission inserts into server_process_mergeable_barriers on every
-- registration, so after this migration such a build cannot register and so cannot start, and its
-- merge window's reads select the MERGEABLE columns, so they fail. The rollback target of a
-- deployment that ran this migration is the release that removed the bot or a later one.
-- squawk-ignore ban-drop-table
drop table
    merge_bot_staging_prefixes,
    merge_bot_staging_pushes,
    merge_bot_staging_cancels,
    merge_bot_staging_left,
    merge_bot_staging_claims,
    merge_bot_tells,
    merge_bot_tree_claims,
    merge_bot_tree_checks,
    merge_bot_stagings,
    merge_bot_groups,
    merge_bot_judgements,
    merge_bot_outcome_claims,
    merge_bot_outcomes,
    merge_bot_queue_reads,
    merge_bot_run_causes;

-- squawk-ignore ban-drop-function
drop function merge_bot_index_staging_prefixes();

-- squawk-ignore ban-drop-function
drop function merge_bot_mark_notice_told();

-- squawk-ignore ban-drop-sequence
drop sequence merge_window_judgements;

-- squawk-ignore ban-drop-table
drop table server_process_mergeable_barriers;

alter table pull_request_window_facts
    -- squawk-ignore ban-drop-column
    drop column mergeable_head,
    -- squawk-ignore ban-drop-column
    drop column mergeable_base_ref,
    -- squawk-ignore ban-drop-column
    drop column mergeable_read_at;
