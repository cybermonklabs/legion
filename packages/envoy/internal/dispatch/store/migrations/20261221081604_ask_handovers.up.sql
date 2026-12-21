-- A move reserves one destination for the source. Only the digest of the bearer nonce is stored.
create table ask_handovers (
    source_session text primary key,
    destination_session text not null,
    sandbox_uid uuid not null,
    person text not null,
    nonce_hash bytea not null unique check (octet_length(nonce_hash) = 32),
    expires_at timestamptz not null,
    redeemed_at timestamptz,
    check (source_session <> destination_session)
);

-- Snapshot the open asks at authorization. The recipient cannot operate on asks created later.
create table ask_handover_grants (
    source_session text not null references ask_handovers(source_session) on delete cascade,
    ask_id uuid not null references asks(id) on delete cascade,
    primary key (ask_id, source_session)
);
create index ask_handover_grants_source on ask_handover_grants(source_session);
