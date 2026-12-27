create table public.delivery_frame_reports (
    post_id uuid not null,
    event_id text not null,
    withheld_reason text,
    shown_as_comment boolean not null default false,
    reported_at timestamptz not null default now(),
    primary key (post_id, event_id)
);
