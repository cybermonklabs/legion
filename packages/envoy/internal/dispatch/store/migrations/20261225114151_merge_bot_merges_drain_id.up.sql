-- Fields of the merge journal (merge_bot_merges):
--   drain_id    the id of the drain whose drained row this is, '' on every other row. Each drain
--               of the merge bot names an id of its own in its mode, drain:<id> (mergebot.Drain),
--               and writes its drained row with that id only after each of its pending merge calls
--               has settled, unless the newest row is already that row
--               (mergebotstore.Store.JournalDrained). A drain is done when the repository's newest
--               row is its drained row (mergebotstore.Store.Drained), so the row of an earlier
--               drain, or an earlier row of a reused id, never stands for a later drain.
--   stack_call  true where the bot sent, or was about to send, a stack's merge-async call for the
--               row's unit (mergebotstore.Store.MarkStackCall, written before the call). Such a row
--               with no stack_request is a call that GitHub may have taken before the bot recorded
--               its request: the bot posts nothing on its heads, the bot starts no staging for
--               that repository, and a drain writes no drained row, until each layer merges at its
--               tested head or a recorded push displaces the top layer's tested head after the
--               merge attempt. The release before this one never writes
--               the column, so a stack call it sends and whose request it loses reads as a plain
--               stop and takes the failure post, as that release does today.
--   failure_plan the failure posts the bot will send for this unit. The plan holds the tested
--               heads in order and the reason to post. The bot saves the plan and its layer
--               observations before it posts, and a resumed pass sends the remaining posts.
--               The row remains unsettled until every planned post is acknowledged with a
--               GitHub check-run ID.
-- The layers record an observed tested-head merge even when GitHub omits the squash commit.
--
-- PostgreSQL stores the constant defaults in the catalog, so no row is rewritten. The release
-- before this one neither reads nor writes these columns and its inserts take the defaults. A
-- drained row it writes during the roll has the drain id '' and stands for no drain of this release
-- (internal/dispatch/store/README.md, "Rolling releases").
-- Only the updated release replays a failure plan. Before restoring the earlier image, move each
-- repository out of drain:<id>. The earlier image refuses that mode at startup.
alter table merge_bot_merges
    add column drain_id text not null default '',
    add column stack_call boolean not null default false,
    add column failure_plan jsonb not null default '{}';
