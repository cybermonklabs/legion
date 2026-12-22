-- Fence claims of original task blocks independently of the source issue's management.
create table task_reservation_operations (
    operation uuid primary key,
    issue_key text not null references issues(key) on delete cascade,
    generation bigint not null check (generation > 0),
    tree text not null,
    session text not null,
    block_ids text[] not null check (cardinality(block_ids) > 0)
);

create table task_reservations (
    issue_key text not null references issues(key) on delete cascade,
    block_id text not null,
    generation bigint not null check (generation > 0),
    operation uuid not null references task_reservation_operations(operation) on delete cascade,
    tree text not null,
    session text not null,
    created_at timestamptz not null default now(),
    primary key (issue_key, block_id, generation)
);

create index task_reservations_operation on task_reservations (operation);
