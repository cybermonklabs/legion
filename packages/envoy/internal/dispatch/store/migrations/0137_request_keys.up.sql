-- replaces: 0137_request_keys.up.sql sha256:a50e844ef0ba7898d1f2e29d356deaac4b83deccba07c64eda51404e0afba12f
--
-- INFRA-258: one row per write a caller named with an Idempotency-Key header, which every POST and
-- PATCH route took (api/request_keys.go). The dashboard and the agents' client mint one key per
-- intent and retry under it after a failed fetch, a timeout, or an answer that is no verdict on
-- the key (retriesUnderKey in packages/contracts), none of which says whether the first attempt
-- ran; this row is what makes that retry safe. A repeat of the key with the same request, inside
-- the key's window (contracts.IdempotencyKeyTTL) and once the first has stored its answer, does not
-- run the handler again. A first request whose answer is not stored (storedAnswer,
-- answerHoldsSecret), such as a 401, 408, 429 or most 5xx, and that committed nothing leaves no
-- row, so its repeat runs the handler. A repeat is answered the first request's stored status and
-- body, except where api/request_keys.go answers otherwise. A route of keyedReplays answers from
-- its recovery point (below): what it made, read now. An upload, one of those routes, replays its
-- kept success as stored instead, and reads its version from the point only when no success is
-- kept. The status change answers what its steps stored (replayStatusChange). A route of
-- keyedRereads reads its post again. A stored success that holds a post deleted since, or a
-- document version a delete renamed, is never replayed (answerEndedByDelete). The key with another
-- request is refused 422 KEY_REUSED; a repeat while the first still runs is 409 KEY_IN_FLIGHT.
-- This table replaces two hand-written key tables. One is broadcast_idempotency_keys (migration
-- 0055), the broadcast's own key table before it; from this release on nothing reads or writes it.
-- This release kept it so that a deploy of this release could roll back, and
-- 0141_drop_broadcast_idempotency_keys dropped it in a later release. The other is the
-- single-session send's key table, which the change that added this migration created and removed
-- before it merged; no release shipped it.
--
-- login is whom the key belongs to, as requestKeyLogin (api/request_keys.go) names a caller.
-- request_digest is a SHA-256 of the fields writeRequestFields (api/request_keys.go) writes and
-- then the body (a multipart body with its boundary set aside, which a client mints afresh for
-- every attempt), so a key reused for another request is told from a repeat. method and path are
-- the first request's, which a 422 names.
--
-- A row is in flight while status is null. attempt and leased_at are its lease: the attempt that
-- holds the key, and when it took the key or last renewed it (renewRequestKey, every
-- keyedLeaseRenewal while the handler runs). A repeat past the lease (IdempotencyLease, a minute)
-- presumes the holder's process died. committed_at says whether the holder had committed a write:
-- every transaction the request commits that wrote anything sets it in that same transaction, so
-- it is set exactly when the write is. A lapsed row without it is taken over, attempt + 1, and the
-- request runs again; one with it is answered 409 KEY_COMMITTED, since the write landed and its
-- answer was lost. Two cases differ: a row whose recovery point its route replays is answered from
-- that point, and a lapsed status change with no answer and no finished mark is taken over
-- whatever it committed. Every write the holder makes to this row is scoped to its own attempt, so
-- the one it no longer holds changes nothing, and a write it would commit after losing the key is
-- refused. A null leased_at is a lease released at once (a 5xx after the request committed). status,
-- headers and response are the stored answer: the headers its handler set (a Content-Type among
-- them) and its body, response null with a status set being an answer larger than Dispatch keeps
-- (keyedAnswerKept), replayed as ANSWER_NOT_KEPT. At this release a 5xx, 401, 408 and 429 were
-- never stored. The checks hold the row to those states: an answered row holds no lease, and
-- nothing of an answer is stored without its status.
--
-- recovery is the recovery point a keyed write commits with its own rows, in the same transaction
-- (Brandur Leach's "Implementing Stripe-like Idempotency Keys in Postgres"). The writes that keep
-- one are those that call bindRequestKeyRecovery or queueRequestKeyRecovery (api/request_keys.go),
-- and the status change, which keeps the head of its progress there and each step's entry in a row
-- of request_key_steps (api/status_change_recovery.go). A
-- write that also delivers to sessions keeps what it made: the message a single-session send or an
-- issue message made, the broadcast, the comment whose mentions deliver it. A row that holds one of
-- those points is answered from it - the delivery still owed resumed, then what it made read
-- again - however its first request ended, so a send is never made twice and never left unmade
-- when the process died between its commit and this row's answer.
--
-- At this release created_at bounded a key's life: the suggestion-outcome sweep's pass deleted
-- every row older than IdempotencyKeyTTL (24 hours), on the created_at index, and a repeat that
-- found an older row not yet swept treated the key as unused.
--
-- request_keys_owed_sends holds the keys of the sends still in flight - a recovery point naming a
-- message, and no answer yet - which the delivery sweep reads once a minute for a send whose
-- process died before its first delivery attempt (api/delivery_sweep.go, owedKeyedSend). Without
-- it that read would scan every key of the last day.
--
-- A new table: nothing existing is read, locked or rewritten here, and the release before this
-- one neither reads nor writes it, which is what a rolling update requires of a migration
-- (`internal/dispatch/store/README.md`).
--
-- `request_keys_created_at` is the sweep's `created_at` index. The partial
-- `request_keys_owed_sends` index also keys `created_at`.
-- replaces: 0137_request_keys.up.sql sha256:f045836a12bbdefb4188ea2e2ade0d173fda60e4f0445a893bbc19ed4d055ad0
-- replaces: 0137_request_keys.up.sql sha256:5195c7defd6a5a8fc5bbf293699381038bdecead9ecc2c5dcbe4d00d8c9d3319
-- replaces: 0137_request_keys.up.sql sha256:3b22f31fd08eebcacb9cfac56bac2f6c39658e6d248f7afbb4d6668822abb1bf
-- replaces: 0137_request_keys.up.sql sha256:e3f2de4fd26bc475abf418e40371508b926247c934c179f0218f2b30ba4ab998
-- replaces: 0137_request_keys.up.sql sha256:98a0c7f66d3c426d0ebb04a37e53c1b7137ac59bf0d8a5ad03fc5e325bc784b0
-- replaces: 0137_request_keys.up.sql sha256:6a155acb5c73600b881d9d01e0150399390717338183afbc52f9a39bf2e806cc
--
-- It follows `0129_document_edit_notices`, `0130_comments_written_version`,
-- `0131_asks_written_version`, `0132_component_facts`, `0133_comments_written_version_backfill`,
-- `0134_asks_written_version_backfill`, `0135_server_processes` and `0136_dashboard_assets`, which
-- already use the preceding migration numbers.
create table request_keys (
  login text not null,
  idempotency_key text not null,
  request_digest text not null,
  method text not null,
  path text not null,
  attempt integer not null default 1,
  leased_at timestamptz default now(),
  status integer,
  headers jsonb,
  response bytea,
  recovery jsonb,
  committed_at timestamptz,
  created_at timestamptz not null default now(),
  primary key (login, idempotency_key),
  check (attempt >= 1),
  check (status is null or leased_at is null),
  check (status is not null or (headers is null and response is null))
);

create index request_keys_created_at on request_keys (created_at);
create index request_keys_owed_sends on request_keys (created_at)
  where status is null and recovery ? 'message_id';
