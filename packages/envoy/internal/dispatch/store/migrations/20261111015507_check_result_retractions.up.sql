-- 20261111015507_check_result_retractions.up.sql
-- replaces: 20261111015507_check_result_retractions.up.sql sha256:e856569450a089db7374a520d8bb6fd293a488072f334c6e0681787c275c40ac
--
-- One row per retracted result: the record that says a stored result of a `check` block is
-- wrong (dispatch result --retract). A retraction updates and deletes nothing in check_results,
-- so both records stay readable: the result with its own actor, and the retraction with its
-- reason and actor.
--   result_id    the retracted result, and this table's key. One retraction per result: a
--                second retraction of one result is refused by this primary key and by the
--                route before it.
--   reason       why the result is wrong, which the person or session who retracted it wrote.
--   session      the session that retracted it ('' for a person), as check_results records one.
--   actor        the actor that retracted it, in the jsonb shape check_results stores an actor
--                in. Some tables, such as write_suggestions, related_checks, near_copy_checks
--                and writing_check_events, store an actor as actor_kind and actor_id text
--                instead.
--   created_at   when the retraction was written.
--   event_seq    the seq of the result.retracted event on the check's issue, so a reader can
--                find the event this row was written by.
--
-- A table of its own rather than another check_results row. check_results refuses a row that
-- is not a whole result: its CHECK constraints hold role, commit_sha and verdict, so a
-- retraction stored there would have to carry a verdict of 'pass' or 'fail' that nobody
-- measured. loadCheckResults then hands every row of that table to the results listing and to
-- the Verification page, so that false verdict would have to be hidden again from every
-- reader.
--
-- A new table: nothing existing is read or rewritten. Its foreign key holds check_results in
-- SHARE ROW EXCLUSIVE until the migration's transaction commits, so a write of a result waits
-- behind it while a read does not. The release before this one neither reads nor writes the new
-- table, so it rolls beside this one (`internal/dispatch/store/README.md`). Rolling back past it
-- is an image rollback alone.
-- replaces: 20261111015507_check_result_retractions.up.sql sha256:a8145fa2c7269bbb3b598b3dd11e1dc2b1a557665ff38c39ee7c2feeb8cbbb8f
-- replaces: 20261111015507_check_result_retractions.up.sql sha256:929bd3aad8010e90995f8241ff3bc62aac8a8901de7e12e737aa98fe10736e1b
create table check_result_retractions (
    result_id uuid primary key references check_results (id) on delete cascade,
    reason text not null check (reason <> ''),
    session text not null default '',
    actor jsonb not null,
    created_at timestamptz not null default now(),
    event_seq bigint
);
