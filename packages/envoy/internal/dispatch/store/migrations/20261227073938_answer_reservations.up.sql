alter table delivery_intents add column answer_eligible boolean not null default false;

create table answer_grants (
    recipient text not null check (recipient <> ''),
    delivery text not null check (delivery <> ''),
    route text not null check (route in ('dispatch.comment_reply','dispatch.message_reply','envoy.send','envoy.publish')),
    origin text not null check (origin <> ''),
    created_at timestamptz not null default now(),
    revoked_at timestamptz,
    primary key (recipient, delivery)
);

create table answer_runtime_bindings (
    recipient text not null,
    delivery text not null,
    session text not null check (session <> ''),
    principal text not null check (principal <> ''),
    revoked_at timestamptz,
    primary key (recipient, delivery, session, principal),
    foreign key (recipient, delivery) references answer_grants (recipient, delivery)
);

create table answer_delivery_attempts (
    route text not null,
    origin text not null,
    target text not null,
    attempt integer not null check (attempt > 0),
    recipient text not null,
    delivery text not null,
    primary key (route, origin, target, attempt),
    foreign key (recipient, delivery) references answer_grants (recipient, delivery)
);

create table answer_post_keys (
    key text primary key check (key ~ '^[0-9a-f]{32}$'),
    recipient text not null,
    delivery text not null,
    route text not null,
    origin text not null,
    post_id uuid not null,
    created_at timestamptz not null default now(),
    unique (recipient, delivery),
    foreign key (recipient, delivery) references answer_grants (recipient, delivery)
);

create index answer_grants_origin on answer_grants (route, origin);
create index answer_attempts_grant on answer_delivery_attempts (recipient, delivery, attempt desc);
