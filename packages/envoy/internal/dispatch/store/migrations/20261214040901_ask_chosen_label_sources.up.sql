create table ask_chosen_label_sources (
    ask_id uuid not null references asks(id) on delete cascade,
    answered_at timestamptz not null,
    answered_by text not null,
    sources jsonb not null check (jsonb_typeof(sources) = 'array'),
    primary key (ask_id, answered_at, answered_by)
);
