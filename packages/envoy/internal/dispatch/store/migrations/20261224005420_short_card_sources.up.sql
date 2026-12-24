create table going_request_sources (
    request_id uuid not null references going_requests(id) on delete cascade,
    kind text not null,
    source_id text not null,
    primary key (request_id, kind, source_id)
);
