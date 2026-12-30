-- A generation separates a reused invocation id from its previous steps, and the slash in
-- each physical key keeps it outside the alphabet accepted from callers.
-- Physical key rows keep their own creation time so an admitted late step and its owed
-- delivery can finish after the invocation's shared logical deadline.
-- These additive tables let the previous release keep serving without rewriting its keys.
-- The foreign key briefly locks request_keys in SHARE ROW EXCLUSIVE during migration.
create table request_invocations (
    login text not null,
    invocation_id text not null,
    generation uuid not null,
    digest text not null,
    created_at timestamptz not null default now(),
    primary key (login, invocation_id),
    unique (login, generation)
);

create index request_invocations_created_at on request_invocations (created_at);

create table request_invocation_steps (
    login text not null,
    generation uuid not null,
    step_key text not null,
    physical_key text not null,
    primary key (login, generation, step_key),
    foreign key (login, generation) references request_invocations (login, generation) on delete cascade,
    foreign key (login, physical_key) references request_keys (login, idempotency_key) on delete cascade
);

create index request_invocation_steps_key on request_invocation_steps (login, physical_key);

grant select (login, invocation_id, generation, digest, created_at) on request_invocations to dispatch_reader;
grant select (login, generation, step_key, physical_key) on request_invocation_steps to dispatch_reader;
