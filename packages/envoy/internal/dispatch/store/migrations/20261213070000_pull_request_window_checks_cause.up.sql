-- 20261213070000_pull_request_window_checks_cause.up.sql
--
-- An answer of a head's checks takes that head's reason (checks@<head> in
-- pull_request_window_facts.unread_causes) out of the pull request's facts row. A checks row is
-- answered where it is inserted with unread false, or where a write of its unread leaves it false:
-- a settlement that reads an unread row, or that writes a read row again for a changed view.
-- A mark of the row unread takes nothing out: this release's read of a CI record that fails or
-- finds none stores its fresh reason first (WindowReconcile.keepChecksFailure), and then marks
-- the row. Only the answered head's reason goes; the reasons of other heads and every other
-- answer of the row stay as they are.
--
-- The release before this one answers a head's checks by writing the checks row alone, and marks
-- them unread with no reason. Without these triggers, that release's mark after its own answer at
-- the same head would show the reason an earlier read of this release gave. This release's read of
-- a CI record that answers takes out every checks reason before it writes the row, so there the
-- trigger finds none; for a settlement this release records, the trigger takes the head's reason
-- out.
--
-- The triggers are constraint triggers deferred to the answer's commit, so they take out a reason
-- that a failed read of this release stored while the answer's transaction was still open, which
-- that read's fence on the checks row (keepChecksFailure) could not see. They run in the
-- transaction that holds the checks row locked, so they lock the facts row after the checks row,
-- the order a settlement's ask of an approval check read takes too (commitWindowObservation). They
-- move no updated_at, as keepChecksFailure's write does not, so they fence off no read. Their
-- update changes a row only where the reason is there, so only then does it wake the window
-- (merge_window_notify).
--
-- Creating the triggers takes SHARE ROW EXCLUSIVE on pull_request_window_checks alone, which the
-- runner's lock_timeout (pgmigrate.LockTimeout, 5 s) bounds; no row is read or rewritten.
create function pull_request_window_checks_cause() returns trigger language plpgsql as $$
begin
    update pull_request_window_facts f
    set unread_causes = f.unread_causes - ('checks@' || new.head_sha)
    where f.repo = new.repo and f.number = new.number
        and f.unread_causes ? ('checks@' || new.head_sha);
    return null;
end;
$$;

create constraint trigger pull_request_window_checks_cause_insert after insert on pull_request_window_checks
    deferrable initially deferred
    for each row when (not new.unread) execute function pull_request_window_checks_cause();
create constraint trigger pull_request_window_checks_cause_update after update of unread on pull_request_window_checks
    deferrable initially deferred
    for each row when (not new.unread) execute function pull_request_window_checks_cause();
