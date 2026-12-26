-- The Overview's durable cursor (dispatch-activity-overview): how far its pass has read the
-- issues, so a pass carries the issues that changed since the last one rather than every issue
-- there is.
--
-- `through` is the newest `issues.last_event_at` a committed batch read, null before the first.
-- `key` breaks its ties: two issues can share a last_event_at, so the cursor is the pair, and a
-- batch resumes at it rather than re-reading or skipping its neighbours. A pass that commits
-- nothing leaves both alone, so the next pass starts where this one did.
--
-- It is the one row of the surface, like the pass: a second row would be a second cursor, and
-- two passes reading different places is the fault this prevents.
create table activity_overview_cursor (
    one boolean primary key default true check (one),
    through timestamptz,
    key text,
    -- Whether the first full pass has caught up. Until it has, a pass reads from the cursor
    -- until it runs out of batch, which is the resumable catch-up at boot and at reconnect.
    caught_up boolean not null default false
);
