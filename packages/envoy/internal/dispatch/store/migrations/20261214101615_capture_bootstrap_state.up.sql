-- 20261214101615_capture_bootstrap_state.up.sql
--
-- The durable state of the capture bootstrap's walker (docs' RunCaptureBootstrap), read and
-- written through store's capture_bootstrap.go. The walker takes no lease: a pass claims the one
-- row of capture_bootstrap_state for update skip locked in a short transaction, reads the next page
-- of document ids, moves the cursor past them and commits, and then visits those documents with no
-- lock of the row held.
--
-- capture_bootstrap_state, one row:
--
--   cycle                  how many times the walk has passed the last document and begun again.
--   page_cursor            the last document id a page of the walk claimed, null at a cycle's
--                          start. A document is owed while it holds a unit with no capture record;
--                          the walk's end is no claim that none is.
--   orphan_cursor          the last document id the retirement pages passed among the documents
--                          that hold a capture row or a retention copy, null at their cycle's start.
--   orphan_review_cursor   the last review id the retirement pages passed among the reviews that
--                          hold a carry capture, null at their cycle's start: a review's capture
--                          names no document, so a review whose row is gone is found by its own id.
--
-- capture_over_bound_attempts holds, for each owed unit that could not be recorded within its
-- bound while it was the only unit its transaction covered, its last such attempt: the unit's
-- document, kind (a version or a Keep) and key (the version's number or the Keep's block id), the
-- bound that cut it (the unlocked read snapshot or the recording batch), the build that tried and
-- when, on that build's clock. One row a unit, replaced in place; the transaction that records the
-- unit deletes it. The census counts only the owed units that hold one. No foreign key reaches
-- artifacts: a physical removal leaves the rows to the orphan cleanup with the document's other
-- capture rows.
--
-- The release before this one neither reads nor writes either table, so it rolls beside this one
-- (cmd/dispatch/README.md, "Database migrations"). New tables; nothing existing is locked.
create table capture_bootstrap_state (
    singleton boolean primary key default true,
    cycle bigint not null default 0,
    page_cursor uuid,
    orphan_cursor uuid,
    orphan_review_cursor uuid,
    constraint capture_bootstrap_state_singleton check (singleton),
    constraint capture_bootstrap_state_cycle check (cycle >= 0)
);

insert into capture_bootstrap_state default values;

create table capture_over_bound_attempts (
    artifact_id uuid not null,
    unit_kind text not null,
    unit_key text not null,
    bound text not null,
    recording_build text not null,
    attempted_at timestamptz not null,
    primary key (artifact_id, unit_kind, unit_key),
    constraint capture_over_bound_attempts_unit_kind_check check (unit_kind in ('version', 'keep')),
    constraint capture_over_bound_attempts_bound_check check (bound in ('unlocked_read', 'recording')),
    constraint capture_over_bound_attempts_names check (unit_key <> '' and recording_build <> '')
);
