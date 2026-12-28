-- Late summary marks remain owed after the one-shot identity fill has finished.
-- Appended ids avoid a unique-message conflict with a drain; no message or progress row is locked.
-- Unverifiable sources stay queued for a later expiry pass without holding newer marks back.
-- Rolling back the image leaves the queue intact; no existing content is rewritten here.
set local lock_timeout = '3s';
create table public.live_undelivered_marks_owed (
    id bigint generated always as identity primary key,
    message_id uuid not null,
    next_attempt_at timestamptz not null default now()
);
create index live_undelivered_marks_owed_due on public.live_undelivered_marks_owed (next_attempt_at, id);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (id, message_id, next_attempt_at) on public.live_undelivered_marks_owed to dispatch_reader;
  end if;
end
$$;

alter table only public.live_undelivered_marks_owed enable row level security;
create policy dispatch_row_security on public.live_undelivered_marks_owed to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.live_undelivered_marks_owed using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on public.live_undelivered_marks_owed from dispatch_app;

create function public.live_undelivered_mark_owed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if tg_op = 'UPDATE' then
        if new.message_id is not distinct from old.message_id then
            return null;
        end if;
    end if;
    insert into public.live_undelivered_marks_owed (message_id) values (new.message_id);
    perform pg_notify('dispatch_events', '');
    return null;
end
$$;
revoke all on function public.live_undelivered_mark_owed() from public;

create trigger live_undelivered_mark_owed
    after insert or update of message_id on public.outbox_role_undelivered_notes
    for each row when (new.message_id is not null)
    execute function public.live_undelivered_mark_owed();
