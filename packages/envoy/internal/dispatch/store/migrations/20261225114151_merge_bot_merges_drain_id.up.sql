-- Two columns of the merge journal (merge_bot_merges):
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
--               tested head or the top layer's head moves. The release before this one never writes
--               the column, so a stack call it sends and whose request it loses reads as a plain
--               stop and takes the failure post, as that release does today.
--
-- Two columns with constant defaults: Postgres stores each default in the catalog, so no row is
-- read or rewritten, and each row written before reads '' and false. The release before this one
-- neither reads nor writes them, and its inserts name their columns and take the defaults, so it
-- rolls beside this one (internal/dispatch/store/README.md, "Rolling releases"): a drained row it
-- writes during the roll has the drain id '' and stands for no drain of this release. Rolling back
-- needs only the image while no repository's mode is drain:<id>; the release before this one
-- refuses that mode at startup, so move such a repository to another mode first.
alter table merge_bot_merges
    add column drain_id text not null default '',
    add column stack_call boolean not null default false;
