-- 20270102081002_answer_writer_evidence.up.sql: who received and who answered an original delivery (INFRA-204, "One
-- answer").
--
-- answer_original_bindings holds the exact session and principal that first received each delivery of an answer grant.
-- It is written once, apart from answer_runtime_bindings, whose writers a transfer changes.
--
-- answer_callback_receipts holds each reply that the reply handler wrote for a delivery's callback, in the transaction
-- that creates the reply, so a lost HTTP answer leaves the same record as an answered one: the route and the post that
-- it replies to, the delivery's recipient, key and try, the session and principal that wrote it, the reply's post, and
-- whether the callback carried an answer key. An old callback without a key has no grant, so the table names none.
--
-- As with the tables of 20270102081001_answer_reservations, only the server reads and writes them, as the tables'
-- owner, so both are closed to the request roles (RowSecurityServer without Requests), and the read role
-- (dispatch_reader) reads every column, none of which holds a credential.
--
-- Locks: the foreign key of answer_original_bindings takes SHARE ROW EXCLUSIVE on answer_grants, which stands before
-- this file, so the file waits for it 3 s at most. Both tables are new, and the release before this one names neither.
set local lock_timeout = '3s';

create table public.answer_original_bindings (
  recipient text not null,
  delivery text not null,
  session text not null check (session <> ''),
  principal text not null check (principal <> ''),
  primary key (recipient, delivery),
  foreign key (recipient, delivery) references public.answer_grants (recipient, delivery)
);

create table public.answer_callback_receipts (
  route text not null check (route in ('dispatch.comment_reply', 'dispatch.message_reply')),
  origin text not null,
  recipient text not null check (recipient <> ''),
  delivery text not null check (delivery <> ''),
  attempt bigint not null check (attempt > 0),
  session text not null check (session <> ''),
  principal text not null check (principal <> ''),
  post_id uuid not null,
  keyed boolean not null,
  primary key (route, origin, recipient, attempt)
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (recipient, delivery, session, principal) on public.answer_original_bindings to dispatch_reader;
    grant select (route, origin, recipient, delivery, attempt, session, principal, post_id, keyed)
      on public.answer_callback_receipts to dispatch_reader;
  end if;
end
$$;

alter table only "public"."answer_original_bindings" enable row level security;
create policy dispatch_row_security on "public"."answer_original_bindings" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."answer_original_bindings" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."answer_original_bindings" from dispatch_app;
alter table only "public"."answer_callback_receipts" enable row level security;
create policy dispatch_row_security on "public"."answer_callback_receipts" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."answer_callback_receipts" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."answer_callback_receipts" from dispatch_app;
