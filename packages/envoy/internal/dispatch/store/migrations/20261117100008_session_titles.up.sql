-- 20261117100008_session_titles.up.sql
-- replaces: 20261117100008_session_titles.up.sql sha256:cf2ccbf3199420010c1d03379ce05453b04c2f01631ea9be409230a28ad9b24b
--
-- Each session's title, stored on a row of its own keyed by the session (dispatch://INFRA-2916,
-- R13). A page that names a session reads its title here by primary key, beside the rows it names
-- it on, rather than resolving it out of the events table on every read: the read before
-- cybermonklabs/legion#3517 cost 42 to 133 ms a paint, and #3517's still reads events on each
-- one. The row is written in the transaction that inserts an event whose actor is a session
-- stamping a title, the newest event winning.
--   session_id      the session, and the row's identity.
--   title           the title the session's newest titled event stamped. The check refuses an
--                   empty one: a session with no title has no row, and a reader that finds none
--                   names the session by its id, as it did when no event carried a title.
--   titled_at       the time of that event, which a later write compares with so an older
--                   event never takes a newer title's place.
--
-- One new table: nothing existing is read or rewritten, and the release before this one neither
-- reads nor writes it, so the two builds run over it together
-- (`internal/dispatch/store/README.md`). Rolling back past it is an image rollback alone.
-- replaces: 20261117100008_session_titles.up.sql sha256:8d08d9f281b330f108a601fe5ce21182491a8629a9f895a99d19498c610e2b09
--
-- `delivery.ResolveSessionTitles` makes one `session_id = any($1)` read of `session_titles_pkey`
-- for a page's whole list. The measured `distinct on` read before #3517 used three projects and
-- 812,386 events; #3517's ordered read took one range of `events_session_actor_created_at_idx` per
-- session. `titled_at` is the event's `created_at`. With no foreign key, the new table is the only
-- table the migration locks; it commits in milliseconds.
create table session_titles (
    session_id text primary key,
    title text not null check (title <> ''),
    titled_at timestamptz not null
);
