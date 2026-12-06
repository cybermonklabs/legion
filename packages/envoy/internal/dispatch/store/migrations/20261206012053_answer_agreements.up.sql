-- 20261206012053_answer_agreements.up.sql
--
-- A person's Agree on one answer: the person says that answer was right. The mark endorses the
-- answer its ask held when the person marked it, named by the id of that answer's ask.answered
-- event (the one event of the answer that answerEventsQuery keeps, api/asks.go) and by the
-- answer's own `at`, so a later answer to the same ask carries no mark. PUT
-- /api/v1/asks/{id}/agreement writes and removes a person's own row, and GET
-- /api/v1/me/agreements reads a person's own rows, each with the first answer its ask took after
-- the marked one.
--
-- login is the canonical person login (model.CanonicalLogin), the form user_ask_snooze (0048) and
-- the other per-person tables key on, so one person holds one mark on an answer however their
-- identity source spells their login. agreed_at is the moment of the first mark by its kind of
-- maker (below): marking the same answer again keeps it. A deleted ask takes its marks with it.
-- answer_event_id names no foreign key: events is the log, which no per-person row references.
--
-- token_id and session record who made the mark, as an answer event's act records them
-- (model.ActorAct, built by api's actingPerson): token_id the personal token the request
-- presented, and session the session the act names, which a signed-in session's token (`dispatch
-- login`) records alone. A mark made in the browser leaves both null. A mark a personal token or a
-- signed-in session made is the person's agent's word, not the person's own, so GET
-- /api/v1/me/agreements names its agent (through_token) and the owner proxy counts only a mark
-- with none as the person's agreement. The person's own mark is never lost to an agent: an
-- agent's mark or unmark over a browser mark changes nothing. Otherwise the row records its latest
-- maker: the browser's mark over an agent's replaces the maker and agreed_at, an agent's over
-- another agent's replaces the maker alone, and the browser's unmark takes off any mark. token_id
-- names no foreign key either: a token deleted afterwards leaves the mark's record of it.
--
-- answer_agreements_login_agreed reads one person's marks newest first, and
-- answer_agreements_ask_login a person's marks on the asks a page names.
--
-- Creating the table and its indexes locks only the new relations and takes SHARE ROW EXCLUSIVE
-- on asks for the foreign key, until the transaction commits. It reads, rewrites and backfills no
-- stored row. The census answers zero, and the previous release neither reads nor writes the new
-- table.
create table answer_agreements (
    login text not null,
    ask_id uuid not null references asks(id) on delete cascade,
    answer_event_id bigint not null,
    answer_at timestamptz not null,
    agreed_at timestamptz not null default now(),
    token_id text,
    session text,
    primary key (login, answer_event_id)
);

create index answer_agreements_login_agreed on answer_agreements (login, agreed_at desc, answer_event_id desc);

create index answer_agreements_ask_login on answer_agreements (ask_id, login);
