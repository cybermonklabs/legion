-- replaces: 0129_document_edit_notices.up.sql sha256:df5ab374696779217dcfe5d2317225e0482d798524406a07ed524769f5ff6656
-- replaces: 0129_document_edit_notices.up.sql sha256:6e9e522823424e212f4ceaa72ecbce78b38451778d5b1a4d3103b248709104f8
-- replaces: 0129_document_edit_notices.up.sql sha256:8f3eb238610f8090c391cfe4745a3ddb3cd751a807aeb946e081cc997c02970a
-- replaces: 0129_document_edit_notices.up.sql sha256:0c33289476ee90be62d53b721b105c3f625cff8809e66e71aefaf878ff974963
-- A person's pending edit notice, one row per document. When a person's browser edit
-- settles into a version, the settlement opens this row, or moves it on, in its own transaction
-- (docs.recordEditNotice): from_version is the version before the first person's version of the
-- quiet window, to_version the last one, editors every person who wrote one, last_editor the
-- actor the notice's event carries, and due_at the end of the quiet window, which each later
-- person's version moves. A leased sweep (docs.RunEditNotices) deletes each due row and appends
-- one artifact.human_edited event for it in the same transaction. The window is a row, not a
-- timer in memory, so a notice still pending when a process stops is sent by the next sweep of
-- any process.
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
