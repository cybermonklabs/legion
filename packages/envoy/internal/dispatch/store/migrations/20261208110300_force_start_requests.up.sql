-- Authorized Force start requests and daemon decisions are new, additive tables.
-- The request and its issue event commit together. event_seq is the sequence the
-- append actually assigned. Raw labels fence lifecycle changes in the daemon.
-- These rows contain attribution and scope words, never credentials or token hashes.
-- A decision's primary key makes publication write-once under the issue owner lock.
-- Dispatch accepts delayed publication of an already committed daemon decision:
-- only the daemon judges the request's deadline, lifecycle and generation.
--
-- This creates empty tables and indexes. Foreign keys take SHARE ROW EXCLUSIVE
-- on projects and issues for the short catalog transaction. No row is rewritten.
-- Earlier builds use neither table and keep serving over this schema. Rollback is
-- an image rollback alone: leave both tables and their stored decisions in place.
-- A pre-feature server has no recovery route and no decision writer. Restore a
-- compatible server to recover unknown outcomes. Never delete requests to retry them.
create table force_start_requests (
  request_id uuid primary key,
  project_key text not null references projects(key),
  issue_key text not null references issues(key),
  event_seq bigint not null check (event_seq > 0),
  labels text[] not null,
  actor jsonb not null,
  credential_kind text not null check (credential_kind in ('cookie', 'personal_token', 'broker_token')),
  scopes text[] not null,
  created_at timestamptz not null,
  deadline timestamptz not null check (deadline > created_at)
);
create index force_start_requests_issue on force_start_requests (issue_key, created_at, request_id);

create table force_start_decisions (
  request_id uuid primary key references force_start_requests(request_id),
  state text not null check (state in ('started', 'refused')),
  generation bigint check (generation >= 0),
  code text not null,
  message text not null,
  event_seq bigint not null check (event_seq > 0),
  published_by jsonb not null,
  published_at timestamptz not null default clock_timestamp(),
  check ((state = 'started' and code = '' and message = '') or
         (state = 'refused' and btrim(code) <> '' and btrim(message) <> ''))
);
