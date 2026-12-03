-- 20261117002045_artifact_retirements.up.sql — when a document was retired.
--
-- One row per retired document, keyed by its artifacts row's id. A retired document leaves every
-- list of its issue's or its project's documents and plays no role, while its row, its versions,
-- its reviews, its comments, its block texts and its slug stay, so its address and its versions
-- stay readable and a citation of it stays valid.
--
-- retired_at is the first retirement's time, which keeps the document retired in reads at a
-- past cut. last_retired_at is the latest retirement's time. updates_through is the highest
-- stored update or checkpoint ceiling at that retirement, or zero for neither. RetireDocument
-- records it after the retiring transaction's document writes. A retired decisions document is
-- owed again when rollback writes a later version or leaves content above the update mark.
--
-- docs.RetireDocument inserts the row, clears the role, states the document's node gone and
-- appends document.retired in one transaction. The decisions step temporarily clears the row
-- to convert a rollback edit. In the same transaction it either retires the document again,
-- keeping retired_at, or restores the old row unchanged. Deleting the document's artifacts row
-- cascades to this table, so the release before can still remove a retired document.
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
    retired_at timestamptz not null default now(),
    last_retired_at timestamptz not null default now(),
    updates_through bigint not null default 0
);
