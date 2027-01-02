-- 20261224234617_kept_delivery_forwards.up.sql
--
-- The copies of Dispatch's delivery of a post that the listener kept for a role's next holder and
-- told Dispatch it forwarded to the session that holds the role (bus.KeptCopyForwarded, read by
-- the outbox in internal/dispatch/outbox/role_forward_notices.go): one row per copy, post and role,
-- written when the outbox reads the listener's notice of that copy, whether or not any attempt is
-- queued under the copy's envelope yet, and the cursor of that read.
--
-- The attempt a copy carries is recorded queued, with the copy's envelope id, when the API's send
-- reports (internal/dispatch/api, settleRelayIntent), and a listener's notice can be read
-- before that: the role's holder can claim the role and take the copy while the send's report waits
-- on the API's own transaction. The notice then finds the attempt still pending and settles
-- nothing, so the API reads this table, in the transaction that would write queued and under the
-- lock on the same owner the outbox's record takes, and settles the attempt sent to the session
-- instead. Both orders end with the attempt sent, naming the session the copy reached, as
-- kept_delivery_expiries does for a copy that ended with no session taking it.
--
-- envelope_id, role, post_kind and post_id are the key kept_delivery_expiries holds, for the same
-- reasons: the copy's envelope id, which every attempt of the post the copy carried records; the
-- role the copy was kept on, which the notice names and the outbox checks against the copy it reads
-- back from that role's kept lane; and the comment or message the copy delivers. session_id is the
-- session the listener forwarded the copy to, or that had taken it already. recorded_at is when the
-- outbox recorded the notice, and a row is kept as long as a kept_delivery_expiries row is
-- (store.KeptDeliveryExpiryRetention), for the same one reader, and pruned by the same pass.
--
-- outbox_kept_forward_cursor is its one row: the stream sequence of the last forward notice the
-- outbox read, and the identity of the stream it counts in, as outbox_kept_expiry_cursor is for the
-- expiry notices.
--
-- Two new tables: nothing existing is read, locked or rewritten here, and the release before this
-- one neither reads nor writes them, which is what a rolling update requires of a migration
-- (cmd/dispatch/README.md, "Database migrations").
create table kept_delivery_forwards (
    envelope_id text not null,
    role text not null,
    post_kind text not null check (post_kind in ('comment', 'message')),
    post_id uuid not null,
    session_id text not null check (session_id <> ''),
    recorded_at timestamptz not null default now(),
    primary key (envelope_id, role, post_kind, post_id)
);

create table outbox_kept_forward_cursor (
    id boolean primary key default true check (id),
    sequence bigint not null,
    stream_id text not null
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (envelope_id, post_id, post_kind, recorded_at, role, session_id)
      on public.kept_delivery_forwards to dispatch_reader;
    grant select (id, sequence, stream_id)
      on public.outbox_kept_forward_cursor to dispatch_reader;
  end if;
end
$$;
