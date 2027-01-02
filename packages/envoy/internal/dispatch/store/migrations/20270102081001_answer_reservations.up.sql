-- 20270102081001_answer_reservations.up.sql: one stored answer for each original delivery (INFRA-204, "One answer").
--
-- delivery_intents.answer_eligible marks an intent that a build of this release wrote, whose tries may still get an
-- answer grant at a send or a transfer. It is false in each row of a build before this one, which gives no grant.
--
-- answer_grants holds, for each original delivery, the one place that its answer goes: recipient is the addressee that
-- the delivery was first sent to (a session or a role), delivery is the delivery's key, route is the reply route, and
-- origin is the post or message that the answer replies to. The answer key is listenerwire.AnswerKey over these four
-- values. route and origin never change for a delivery; revoked_at ends the grant. answer_runtime_bindings holds the
-- sessions and principals that may write the answer, each until its revoked_at. answer_delivery_attempts ties each
-- numbered try of a route's post to a target to the grant whose answer it may give. answer_post_keys holds the first
-- reply stored for each answer key, with no expiry: a later keyed post from any writer that the grant admits gets that
-- reply back, and a key of another grant is refused (package answerstore).
--
-- Only the server reads and writes the four tables, as the tables' owner, in the transactions of the reply routes and
-- of the relay. No request does, so each table is closed to the request roles: class RowSecurityServer without
-- Requests in RowSecurityClasses. The read role (dispatch_reader) reads every column. No column holds a credential:
-- answer_post_keys.key is a digest of the row's own four values.
--
-- Locks: the new column takes ACCESS EXCLUSIVE on delivery_intents, the one table of this file that stands before it,
-- so the file waits for it 3 s at most. The four tables are new. The release before this one names none of them and
-- writes no answer_eligible, whose default it keeps, so a rollback is an image rollback.
set local lock_timeout = '3s';

alter table public.delivery_intents add column answer_eligible boolean not null default false;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (answer_eligible) on public.delivery_intents to dispatch_reader;
  end if;
end
$$;

create table public.answer_grants (
  recipient text not null check (recipient <> ''),
  delivery text not null check (delivery <> ''),
  route text not null check (route in ('dispatch.comment_reply', 'dispatch.message_reply', 'envoy.send', 'envoy.publish')),
  origin text not null check (origin <> ''),
  created_at timestamptz not null default now(),
  revoked_at timestamptz,
  primary key (recipient, delivery)
);

create table public.answer_runtime_bindings (
  recipient text not null,
  delivery text not null,
  session text not null check (session <> ''),
  principal text not null check (principal <> ''),
  revoked_at timestamptz,
  primary key (recipient, delivery, session, principal),
  foreign key (recipient, delivery) references public.answer_grants (recipient, delivery)
);

create table public.answer_delivery_attempts (
  route text not null,
  origin text not null,
  target text not null,
  attempt bigint not null check (attempt > 0),
  recipient text not null,
  delivery text not null,
  primary key (route, origin, target, attempt),
  foreign key (recipient, delivery) references public.answer_grants (recipient, delivery)
);

create table public.answer_post_keys (
  key text primary key check (key ~ '^[0-9a-f]{32}$'),
  recipient text not null,
  delivery text not null,
  route text not null,
  origin text not null,
  post_id uuid not null,
  created_at timestamptz not null default now(),
  unique (recipient, delivery),
  foreign key (recipient, delivery) references public.answer_grants (recipient, delivery)
);

create index answer_grants_origin on public.answer_grants (route, origin);
create index answer_attempts_grant on public.answer_delivery_attempts (recipient, delivery, attempt desc);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (recipient, delivery, route, origin, created_at, revoked_at) on public.answer_grants to dispatch_reader;
    grant select (recipient, delivery, session, principal, revoked_at) on public.answer_runtime_bindings to dispatch_reader;
    grant select (route, origin, target, attempt, recipient, delivery) on public.answer_delivery_attempts to dispatch_reader;
    grant select (key, recipient, delivery, route, origin, post_id, created_at) on public.answer_post_keys to dispatch_reader;
  end if;
end
$$;

alter table only "public"."answer_grants" enable row level security;
create policy dispatch_row_security on "public"."answer_grants" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."answer_grants" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."answer_grants" from dispatch_app;
alter table only "public"."answer_runtime_bindings" enable row level security;
create policy dispatch_row_security on "public"."answer_runtime_bindings" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."answer_runtime_bindings" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."answer_runtime_bindings" from dispatch_app;
alter table only "public"."answer_delivery_attempts" enable row level security;
create policy dispatch_row_security on "public"."answer_delivery_attempts" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."answer_delivery_attempts" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."answer_delivery_attempts" from dispatch_app;
alter table only "public"."answer_post_keys" enable row level security;
create policy dispatch_row_security on "public"."answer_post_keys" to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on "public"."answer_post_keys" using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on "public"."answer_post_keys" from dispatch_app;
