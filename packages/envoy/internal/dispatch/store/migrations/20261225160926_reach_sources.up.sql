-- Replay needs the original credential's project limits without exposing them in event payloads.
create table reach_sources (
    kind text not null check (kind in ('event', 'definition', 'document_block')),
    source_id text not null check (source_id <> ''),
    credential jsonb not null check (
        jsonb_typeof(credential) = 'object'
        and credential ?& array['person', 'session', 'broker', 'agent', 'listed']
        and jsonb_typeof(credential->'broker') = 'boolean'
        and jsonb_typeof(credential->'agent') = 'boolean'
    ),
    recipient_revision text,
    recipient_interest_revision text,
    primary key (kind, source_id)
);

create table subscriber_removal_refusals (
    event_id bigint primary key references events(id) on delete cascade
);

alter table doc_ask_block_authors add column reach_credential jsonb;
