-- replaces: 0129_document_edit_notices.up.sql sha256:df5ab374696779217dcfe5d2317225e0482d798524406a07ed524769f5ff6656
--
-- A person's pending edit notice, one row per document. When a person's browser edit
-- settles into a version, the settlement opens this row, or moves it on, in its own transaction
-- (docs.recordEditNotice): from_version is the version before the first person's version of the
-- quiet window, to_version the last one, editors every person who wrote one, last_editor the
-- actor the notice's event carries, and due_at the end of the quiet window, which each later
-- person's version moves. A leased sweep (docs.RunEditNotices) deletes a due row and appends one
-- artifact.human_edited event for it in the same transaction. It deletes the row with no event
-- when the document's issue is closed, or when the notice's two versions differ only in the
-- attributes the server keeps on its typed blocks (serverStateOnly). The window is a row, not a
-- timer in memory, so a notice still pending when a process stops is sent by the next sweep of
-- any process.
--
-- A row with no last_editor and no due_at is a window no person can be named for yet: its
-- versions list people, but the sender of each one's latest edit is unknown (two peers were
-- connected). The sweep never sends it. The next version whose latest edit has a known person
-- sender names that person and sets due_at, and its notice then covers every version of the row.
-- The check holds the two columns together.
--
-- A new table: no existing row is read or rewritten, and the release before this one neither
-- reads nor writes it. It is not lock-free, though: the foreign key takes ShareRowExclusiveLock
-- on artifacts for the length of the migration, which holds off writes to artifacts (an outside
-- reviewer of #2137 measured about 11 ms for the table alone). The migration is one transaction,
-- so that lock is still held while the alter below waits for ACCESS EXCLUSIVE on
-- doc_settlements_pending, which every document append that owes a settlement writes: a long
-- transaction holding that table can hold artifacts writes and every such append behind it for
-- up to pgmigrate.LockTimeout in one attempt. The attempt then rolls back, which frees its locks,
-- and the runner tries again (pgmigrate.RetryLockTimeouts) within
-- pgmigrate.LockTimeoutRetryBudget; the migration run fails only when that budget is spent. The
-- foreign key's on delete cascade keeps the artifact deletes of the release before this one
-- working: a deleted document takes its pending notice with it.
--
-- A settlement of a closed issue's document opens no `document_edit_notices` row, and when it
-- writes a version it deletes the document's row, so neither a reopen inside the quiet time nor the
-- first notice after the reopen reports the edits it saved (`docs/settlement_version.go`,
-- settledEditNotice; `docs/edit_notices.go`, dropEditNotice). The migration
-- also adds nullable `doc_settlements_pending.last_person`, the known latest person sender of the
-- pending edits.
-- The body's comment above the ALTER of doc_settlements_pending says the ALTER takes ACCESS
-- EXCLUSIVE on that table "only for the catalog write": the migration's transaction holds the
-- lock until it commits with its version record.
-- replaces: 0129_document_edit_notices.up.sql sha256:6e9e522823424e212f4ceaa72ecbce78b38451778d5b1a4d3103b248709104f8
-- replaces: 0129_document_edit_notices.up.sql sha256:8f3eb238610f8090c391cfe4745a3ddb3cd751a807aeb946e081cc997c02970a
-- replaces: 0129_document_edit_notices.up.sql sha256:0c33289476ee90be62d53b721b105c3f625cff8809e66e71aefaf878ff974963
create table document_edit_notices (
  artifact_id uuid primary key references artifacts(id) on delete cascade,
  from_version integer not null,
  to_version integer not null,
  editors jsonb not null default '[]'::jsonb,
  last_editor jsonb,
  due_at timestamptz,
  constraint document_edit_notices_named_when_due check ((last_editor is null) = (due_at is null))
);
create index document_edit_notices_due on document_edit_notices (due_at);

-- doc_settlements_pending.last_person: the latest person sender of the document's pending edits,
-- which a version's edit notice names (docs.latestEditSource). last_actor is the sender of the
-- latest edit of any kind, so an agent's edit after a person's replaces it; last_person is
-- written by the same writers under the same advisory lock, by one rule: a person sender sets it,
-- an edit whose sender is unknown and which credits a person clears it, and a session sender, or
-- an unknown sender crediting only sessions, leaves it as it is. Closing an issue does not touch
-- it. A plain nullable add: it rewrites no row, and the ALTER takes ACCESS EXCLUSIVE on
-- doc_settlements_pending only for the catalog write. The release before this one never reads or
-- writes the column, so an update one of its pods appends leaves it as it was.
alter table doc_settlements_pending add column last_person jsonb;
