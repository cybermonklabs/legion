-- 20261223090100_event_recipients.up.sql
--
-- event_recipients holds the static recipients of each event: one row for each event and
-- addressee, a session (addressee_kind 'session', addressee its id) or a role ('role', its name),
-- with why the event goes there (reason), the row's place among the event's destinations in the
-- order the outbox sends them (place), whether the event is a person's of the five types
-- of model.PersonWordsEventTypesSQL (person_words), whether the write wrote the row at the event's
-- commit (at_commit, false for a row of the outbox's lookup path or of the catch-up pass), the
-- event's created_at (event_at) and whether the event goes to the session because it follows the
-- comment's thread (follows_thread), which its copy says. That is true where the session is of the
-- thread and has not left it, and neither the issue's route nor its claim sends it the event. A row
-- of the catch-up pass has false, since published_destinations does not tell it. A row records a
-- decision and holds no send state. The write that
-- appends an event writes its rows in the event's own transaction; the outbox sends a marked event
-- to them with no recipient lookup, and the answers view (sessionanswers) reads a session's rows.
-- No writer makes the states the two named checks refuse: a row of the reason 'published', which
-- the catch-up pass writes from published_destinations, which names no route, is never written at
-- the event's commit, and a role is an addressee only of an issue's route, of an answer's party or
-- of a controller feed, which goes to its project's controller role.
-- event_recipients_key is the table's key, (event_id, addressee_kind, md5(addressee)), and every
-- writer's on conflict names it: the key holds the addressee's md5, as graph_tuples_value_once
-- holds md5(to_id), so no entry of it depends on an addressee's length. A primary key cannot hold
-- an expression, so the table has none. Every writer leaves out a session whose id is past Envoy's
-- bound on a session id (recipients.Statement says why).
-- event_recipients_session serves the answers view's read of a session's rows of a person's words
-- by time, and holds no row that read cannot list; event_recipients_unlisted serves the deletion
-- pass, which reads the rows that read cannot list. All three indexes are built plainly here, on a
-- new and empty table.
--
-- event_recipients_written is the mark: one row for each event this build appends, written by the
-- event's own insert statement, and none for an event an older build appended, whose recipients
-- the outbox still finds through its lookups. It is a table of its own, not a column of events,
-- since adding a column takes ACCESS EXCLUSIVE on events.
--
-- event_recipients_catch_up is the catch-up pass's cursor: one row, which the first pass that
-- computes a bound inserts, holding the published_at and the id of the last event the pass passed.
--
-- None of the three has a foreign key or a trigger of its own; the triggers of
-- 20261223090101_event_recipients_truncated empty them with events.
--
-- The last block grants the read role the tables' columns where the role exists. A database that ran
-- 20261224052013_dispatch_reader_columns before this migration gets no other grant of them. Where
-- this migration runs first, 20261224052013 makes the role if it is absent and grants the columns.
--
-- Expand only: three new tables with their indexes, and no change to an existing table, so this
-- migration locks no existing table. The release before this one neither reads nor writes any of
-- them (cmd/dispatch/README.md, "Database migrations"). Rolling back past it is an image rollback
-- alone; the .down.sql drops the three tables.
create table event_recipients (
    event_id bigint not null,
    addressee_kind text not null check (addressee_kind in ('session', 'role')),
    addressee text not null,
    reason text not null check (reason in ('route', 'claimant', 'credit', 'author', 'follower', 'answer-party', 'previous-claimant', 'controller', 'published')),
    place bigint not null,
    person_words boolean not null,
    at_commit boolean not null,
    event_at timestamptz not null,
    follows_thread boolean not null default false,
    constraint event_recipients_published_check check (reason <> 'published' or not at_commit),
    constraint event_recipients_role_check check (addressee_kind = 'session' or reason in ('route', 'answer-party', 'controller'))
);

create unique index event_recipients_key on event_recipients (event_id, addressee_kind, md5(addressee));

create index event_recipients_session on event_recipients (addressee, event_at)
    where addressee_kind = 'session' and person_words;

create index event_recipients_unlisted on event_recipients (event_id)
    where addressee_kind = 'role' or not person_words;

create table event_recipients_written (
    event_id bigint primary key
);

create table event_recipients_catch_up (
    one boolean primary key default true constraint event_recipients_catch_up_one_check check (one),
    published_at timestamptz not null,
    event_id bigint not null
);

do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (event_id, addressee_kind, addressee, reason, place, person_words, at_commit,
    event_at, follows_thread) on event_recipients to dispatch_reader;
  grant select (event_id) on event_recipients_written to dispatch_reader;
  grant select (one, published_at, event_id) on event_recipients_catch_up to dispatch_reader;
end
$$;
