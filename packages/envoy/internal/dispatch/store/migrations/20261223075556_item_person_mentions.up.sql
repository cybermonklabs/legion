-- Record who named a person on an item separately from thread routing. The inbox may
-- contain subscribers who were never named, so its rows do not backfill this table.
create table item_person_mentions (
    comment_id uuid references comments(id) on delete cascade,
    ask_id uuid references asks(id) on delete cascade,
    message_id uuid references messages(id) on delete cascade,
    login text not null,
    writer jsonb not null,
    check (num_nonnulls(comment_id, ask_id, message_id) = 1)
);

create unique index item_person_mentions_comment on item_person_mentions(comment_id, login) where comment_id is not null;
create unique index item_person_mentions_ask on item_person_mentions(ask_id, login, writer) where ask_id is not null;
create unique index item_person_mentions_message on item_person_mentions(message_id, login) where message_id is not null;
