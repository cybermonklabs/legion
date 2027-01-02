-- replaces: 20261127073000_kept_delivery_expiries.up.sql sha256:8a798e59448118917ac7097809f2ddffe168572cc09d9ddef3008ef4e214768d
-- replaces: 20261127073000_kept_delivery_expiries.up.sql sha256:ec5c2157853b51a3157f5e54866d3b8d265c3c53a6d9f44822f5269c41ba1c94
create table kept_delivery_expiries (
    envelope_id text not null,
    role text not null,
    post_kind text not null check (post_kind in ('comment', 'message')),
    post_id uuid not null,
    forward_unconfirmed boolean not null default false,
    recorded_at timestamptz not null default now(),
    primary key (envelope_id, role, post_kind, post_id)
);
