create table public.kept_delivery_copy_expiries (
    envelope_id text not null,
    role text not null,
    post_kind text not null check (post_kind in ('comment', 'message')),
    post_id uuid not null,
    copy_sequence bigint not null check (copy_sequence > 0),
    forward_unconfirmed boolean not null default false,
    recorded_at timestamptz not null default now(),
    primary key (envelope_id, role, post_kind, post_id, copy_sequence)
);

create table public.outbox_role_comment_sends (
    event_id bigint not null,
    role text not null,
    comment_sends jsonb not null,
    created_at timestamptz not null default now(),
    primary key (event_id, role)
);
