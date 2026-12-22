-- replaces: 20261101144901_handoffs.up.sql sha256:0d4f79c1ca7a11c2597c6498fa3f4d982f23cdeea05e1e006028da50c2b7a82b
--
-- 20261101144901_handoffs.up.sql — phase handoffs recorded on their issue.
--
-- sjawhar/legion#2354: Legion's phase handoffs move from committed `.legion/<KEY>/<phase>.json`
-- files to records on the Dispatch issue. This migration creates handoffs, the phase handoffs a
-- session records on its issue (api/handoffs.go): one row per handoff a session writes (POST
-- /api/v1/issues/{key}/handoffs/{phase} or POST /api/v2/issues/{key}/handoffs), holding id,
-- issue_key, phase, version, body, author and created_at.
--
-- - id is the row's own uuid, the record GET /api/v1/handoffs/{id} answers.
-- - issue_key is a foreign key to issues, on delete cascade.
-- - phase is checked to be a lowercase slug, the route's `{phase}` (Legion writes plan, implement,
--   test and review); the check holds the rule the API refuses first, so direct SQL cannot write
--   another.
-- - version counts from 1 within the issue and phase. The API writes coalesce(max(version), 0) + 1
--   in the insert itself, after requireOpenOwner has taken the issue's owner lock (store.LockOwner,
--   a transaction advisory lock), so two writes to one issue take their versions one after the
--   other; the unique constraint holds that no two rows ever share one.
-- - body is the text the session sent, with its line endings stored as line feeds
--   (pmdoc.LineFeeds). It is one JSON object, which the API checks on write. It is in a text
--   column rather than jsonb, so a read answers the bytes stored: jsonb would reorder keys, drop
--   duplicates and whitespace, and refuse the \u0000 escape. The API caps it at
--   contracts.DispatchHandoffBodyMax bytes.
-- - author is the writing session's actor, as messages.author is.
-- - created_at is when the row was written.
--
-- The rows go with their issue (on delete cascade). A new table that no earlier release names:
-- nothing existing is read or rewritten, and the release before this one never names it, so it
-- rolls (`internal/dispatch/store/README.md`).
-- replaces: 20261101144901_handoffs.up.sql sha256:2b94ca17a122d86bf15106dd3bd12b5915d17ed1f4b4366077a940c922fbe6f5
-- replaces: 20261101144901_handoffs.up.sql sha256:04d2fc82a8ed3c75c5f40c55b01b946c7e95276f1e33f4f0728fb96dddfa9b00
-- Its foreign key holds issues in SHARE ROW EXCLUSIVE only while the table is created. Its
-- identifier is the UTC moment it was written, as `migrationid` requires of every migration past
-- the numbered series (`internal/dispatch/store/README.md`).
create table handoffs (
  id uuid primary key default gen_random_uuid(),
  issue_key text not null references issues(key) on delete cascade,
  phase text not null check (phase ~ '^[a-z][a-z0-9-]{0,31}$'),
  version integer not null check (version > 0),
  body text not null,
  author jsonb not null,
  created_at timestamptz not null default now(),
  unique (issue_key, phase, version)
);
