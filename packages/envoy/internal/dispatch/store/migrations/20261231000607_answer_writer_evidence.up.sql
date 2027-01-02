create table answer_original_bindings (
    recipient text not null,
    delivery text not null,
    session text not null check (session <> ''),
    principal text not null check (principal <> ''),
    primary key (recipient, delivery),
    foreign key (recipient, delivery) references answer_grants (recipient, delivery)
);

-- Old unkeyed callbacks do not have a grant. The reply handler records their exact delivery
-- intent and authenticated principal in the same transaction that creates the reply.
create table answer_callback_receipts (
    route text not null check (route in ('dispatch.comment_reply', 'dispatch.message_reply')),
    origin text not null,
    recipient text not null check (recipient <> ''),
    delivery text not null check (delivery <> ''),
    attempt integer not null check (attempt > 0),
    session text not null check (session <> ''),
    principal text not null check (principal <> ''),
    post_id uuid not null,
    keyed boolean not null,
    primary key (route, origin, recipient, attempt)
);
