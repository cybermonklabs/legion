-- 20261229080234_session_tuple_marks.up.sql — marks for sessions named by more than 200 graph tuples.
set local lock_timeout = '500ms';
create table public.session_tuple_marks (
  session_id text primary key,
  place text not null default 'to',
  after_kind text,
  after_at timestamptz,
  after_seq bigint,
  done bigint not null default 0,
  made_at timestamptz not null default now()
);
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (session_id, place, after_kind, after_at, after_seq, done, made_at) on public.session_tuple_marks to dispatch_reader;
  end if;
end
$$;
revoke all on public.session_tuple_marks from public, dispatch_app;
alter table public.session_tuple_marks enable row level security;
create policy dispatch_row_security on public.session_tuple_marks to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.session_tuple_marks using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
