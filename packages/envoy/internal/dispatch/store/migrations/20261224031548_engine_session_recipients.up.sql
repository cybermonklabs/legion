create table engine_session_recipients (
    event_id bigint not null references events(id) on delete cascade,
    session_id text not null check (btrim(session_id) <> ''),
    primary key (event_id, session_id)
);
