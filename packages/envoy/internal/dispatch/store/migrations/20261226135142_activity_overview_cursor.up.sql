-- The initial scan walks issue keys. Events above the safe horizon taken before that scan
-- cover changes that commit behind a scanned key, including the creation of an issue.
create table activity_overview_cursor (
    one boolean primary key default true check (one),
    event_id bigint,
    key text not null default '',
    caught_up boolean not null default false
);
