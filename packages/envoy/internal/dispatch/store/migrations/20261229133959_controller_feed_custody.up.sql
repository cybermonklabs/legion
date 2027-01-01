-- Publishing a controller feed leaves it owed until the holder explicitly accepts it.
create table outbox_controller_feeds (
    event_id bigint primary key references events(id) on delete cascade,
    project_key text not null,
    holder_session text not null,
    sent_since timestamptz not null,
    check_at timestamptz not null default now(),
    accepted_at timestamptz
);

create index outbox_controller_feeds_due on outbox_controller_feeds (check_at, event_id)
    where accepted_at is null;

create index outbox_controller_feeds_project on outbox_controller_feeds (project_key)
    where accepted_at is null;

do $$
begin
    if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
        grant select (event_id, project_key, holder_session, sent_since, check_at, accepted_at)
            on outbox_controller_feeds to dispatch_reader;
    end if;
end
$$;
