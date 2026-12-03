-- 20261117002045_artifact_retirements.up.sql — when a document was retired.
--
-- One row per retired document, keyed by its artifacts row's id. A retired document leaves every
-- list of its issue's or its project's documents and plays no role, while its row, its versions,
-- its reviews, its comments, its block texts and its slug stay, so its address and its versions
-- stay readable and a citation of it stays valid.
--
-- docs.RetireDocument is the one writer of a row: it inserts the document's row, clears the
-- document's role, states the document's node gone and appends document.retired, in one
-- transaction. Two things delete a row: the decisions step, before it converts a version written
-- after the retirement during a rollback (docs' issue pass), and the delete of the document's
-- artifacts row, whose foreign key cascades, so the release before can still remove a retired
-- document.
--
-- Rolling deploy. A new table nothing before this release names: the release before this one names
-- neither the column nor the table, so it lists a retired document as any other for as long as it
-- serves beside this one. Rolling back past this migration is an image rollback alone; the table
-- left behind is read by nothing that release runs.
--
-- The foreign key takes SHARE ROW EXCLUSIVE on artifacts, which waits for writers and for no read;
-- no row is rewritten.
create table artifact_retirements (
    artifact_id uuid primary key references artifacts (id) on delete cascade,
    retired_at timestamptz not null default now()
);
