-- 20270102140020_event_recipients_holder.up.sql
--
-- event_recipients.holders records every session acknowledged for a role's copy of an event:
-- a direct role forward, the role service's answer, or a verified forward from a kept lane.
-- A take-back of an answer reaches those sessions as well as the role.
--
-- Expand only: the new columns have no defaults and the new tables start empty.
-- The previous build can run on this schema, so rollback needs only the previous image.
set local lock_timeout = '500ms';

alter table public.event_recipients add column holders text[];

alter table public.outbox_kept_expiry_cursor
    add column answer_forward_sequence bigint,
    add column answer_forward_stream_id text;

-- The notice survives advancing the stream cursor when the forward is still unconfirmed.
create table public.outbox_kept_answer_forwards (
    stream_id text not null,
    sequence bigint not null,
    noticed_at timestamptz not null,
    notice jsonb not null,
    next_read_at timestamptz not null default now(),
    primary key (stream_id, sequence)
);

create table public.outbox_answer_take_backs (
    event_id bigint not null,
    session_id text not null,
    next_send_at timestamptz not null default now(),
    primary key (event_id, session_id)
);

alter table public.outbox_kept_answer_forwards enable row level security;
alter table public.outbox_answer_take_backs enable row level security;
create policy dispatch_row_security on public.outbox_kept_answer_forwards to dispatch_app using (false) with check (false);
create policy dispatch_row_security on public.outbox_answer_take_backs to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.outbox_kept_answer_forwards
    using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
create policy dispatch_other_roles on public.outbox_answer_take_backs
    using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke all on public.outbox_kept_answer_forwards, public.outbox_answer_take_backs from public, dispatch_app, dispatch_open;

do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (holders) on public.event_recipients to dispatch_reader;
  revoke all on public.outbox_kept_answer_forwards, public.outbox_answer_take_backs from dispatch_reader;
end
$$;
