-- 20261120021308_search_text_versions.up.sql
-- replaces: 20261120021308_search_text_versions.up.sql sha256:ad5ac646b29f2e935d80f59ae7e5806b253a2ab54f537925a905e1f5651a4546
-- replaces: 20261120021308_search_text_versions.up.sql sha256:792f62451057afc44e538f49065fcb2a60bd4390d419177f2bddb457ba62bd99
--
-- One row per version of the text keyword search reads of an issue, a comment, an issue message
-- or an ask, so a search can be answered as that text stood at a past time. A version starts at
-- the event that changed the text and holds until the item's next version, in its owner's seq
-- order, starts. A new version is a new row. The re-read can revise its text, the spec-vector pass can narrow it, and keyword-versions-restore can restore it whole. The keyword table's fill
-- (internal/dispatch/textversions) writes every row from the event log while Dispatch serves, and
-- no migration writes one. A search joins store.TextVersions, the relation of each item's version
-- that held at one time, which store.TextVersionsAt hands out only for a time the fill has
-- reached.
--
--   kind              the kind of item the row is a version of: 'issue', 'comment', 'message' or
--                     'ask', the present search's own kinds and no other, which the check below
--                     holds it to.
--   id                the item: an issue's key, which never changes, or the comment's, message's
--                     or ask's uuid as text.
--   issue_key         the item's issue; null for a comment or an ask on a project document.
--   project_key       the item's project.
--   event_id          the id of the event that started the version.
--   event_seq         that event's seq in its owner's order. An item's events all have one
--                     owner and a seq is unique within an owner, so (kind, id, event_seq) names
--                     one version, and an item's versions are ordered by it.
--   started_at        that event's created_at: the start of the transaction that wrote it.
--   body              the text: an issue's title, a comment's or a message's body, or an ask's
--                     question, a space and ask_search_suffix of its options and answer.
--   body_from         where the body came from, one of five values and no other, which the check
--                     below holds it to: 'event' (the event's payload, whole), 'row' (the item's
--                     present row, which shows no later change), 'blocks' (revision 1 of a
--                     comment's blocks), 'history' (the post's body history) and 'cut' (the
--                     event's own text, cut short, where no other source holds the whole body).
--   spec_artifact_id  the issue's primary document, on an issue's row alone.
--   spec_version      the version of that document the issue's text held, on an issue's row
--                     alone.
--   search            the version's vector, made by the functions the item's own search column is
--                     made by, so a version of an unchanged item equals that column.
--
-- search_text_versions_fill holds the fill's one row:
--
--   id                1, which the check below holds it to.
--   event_id          the cursor: every event whose id is at or below it has its rows.
--   event_at          the created_at of the event at the cursor, which tells a log that was reset
--                     from the log the cursor was read from.
--   reach             the latest time at or before which every event has its rows, stored by the
--                     fill after each batch and never lowered but by a reset, which nulls it
--                     (store.TextVersionsReach computes it again on a read the stored value does
--                     not reach).
--   holder            the fill holder that wrote the last batch.
--   rules             the version of the event rules that wrote the rows up to the cursor, so a
--                     later build that reads more event types knows which events to read again.
--   updated_at        when the row was last written.
--
-- Neither table carries a foreign key. A foreign key locks the table it names, and every table
-- these rows name (issues, comments, messages, asks, artifacts and events) holds rows; and a
-- version is history that must not follow, or be refused by, a later change to the row it names.
--
-- search_text_versions_item_start is the index the relation's test for a later version of the
-- same item reads. search_text_versions_search is the GIN index a search's match reads, built
-- with fastupdate off, so a search never scans a pending list and an insert never empties one.
-- At the original measurement's counts the table and its indexes took about 1.9 GB and grew by 30 to 40 MB a
-- day, above the 1 GiB a migration may touch: once filled, no later migration may lock the table
-- but one the census exempts, and a change to its shape is a new table the fill writes again.
--
-- New tables nothing before this release names: the release before this one neither reads nor
-- writes them, so the two roll side by side
-- (`internal/dispatch/store/README.md`), and the census answers 0
-- because the tables hold no row at this schema. Rolling back past it is an image rollback alone.
-- The identifier is the UTC moment this file was created, as every migration past the numbered
-- series is named.
--
-- `search_text_versions_item_start` keys `(kind, id, started_at)`. The migration locks only the
-- new relations it creates. At those production counts the keyed copy took 2,134 MB; both
-- measurements were about 2 GB.
--
-- The cursor row's `rules` holds the lowest version of the event rules that wrote the rows up to
-- the cursor. Each fill batch keeps the lower of its own and the stored version, so a newer build
-- that takes the hold after an older one does not hide the older one's events.
-- Version 2 adds `message.edited`, `comment.deleted` and `message.deleted`, and reads a cut post
-- body from `post_body_history`. A version 1 fill during the roll skips those events and may read
-- a cut body from a post row changed by a later edit or delete; its batch lowers `rules` to 1.
--
-- Version 2's `rereadBatch` runs before advancing a cursor whose `rules` is below 2, in bounded
-- batches after the pause and before the rest. Its reads use `events_post_text_changes`
-- (`20261121160853_events_post_text_changes`) to scan text-change events through the end of the
-- log under the batch's statement time bound. It decides newly supported events through the
-- cursor against each post's version just before the event, writing a new version unless the
-- table already has it. For a post with a later edit or delete, the re-read also updates a cut-body
-- version read from a source other than the history when the newer rules decide it differently.
-- The last batch alone raises `rules` to 2. A stopped re-read or a later batch that lowers `rules`
-- makes the next version 2 re-read start from the first event without inserting versions twice.
-- The release with version 2 introduced the three event types; reading them through the cursor
-- misses none of the events earlier fill rules skipped.
--
-- Migration `20261120021308_search_text_versions` creates two new tables, which the keyword fill
-- writes (internal/dispatch/api/maintenance.go) and a search at a past time reads
-- (internal/dispatch/api/search.go).
-- `search_text_versions` holds one row for each version of the text that keyword search reads of
-- an issue, a comment, an issue message or an ask.
-- Its key is `(kind, id, event_seq)`, and a new version is a new row.
-- A row is updated in three cases alone: the fill's re-read (textversions.rereadBatch), writes again the rows a fill
-- of a lower rules version decided otherwise than this build's rules;
-- the fill's spec vector pass narrows an issue version once a later version of the same issue has
-- replaced it (migration `20261202072449_search_text_versions_spec`, below);
-- and `envoy-dispatch keyword-versions-restore` writes such a row whole again.
-- `search_text_versions_fill` holds the fill's one cursor row, with the reach the fill stored, the
-- holder that wrote the last batch, the version of the event rules that wrote the rows up to the
-- cursor, and, from migration `20261202072449_search_text_versions_spec` on, the token the spec vector pass's marks carry (20261202072449).
-- `search_text_versions_item_start` on `(kind, id, started_at)` serves the relation's test for a
-- later version of the same item.
-- `search_text_versions_search` is a GIN index on the vector with `fastupdate = off`, so a search
-- never scans a pending list and an insert never empties one.
-- Neither table has a foreign key: a key locks the table it names, and a version is history that a
-- later change to its item must not follow or refuse.
-- It is a new-table migration: it holds only `create table` and `create index` on the two new
-- tables, the release before it neither reads nor writes them, and its census answers `0`.
-- No migration writes a row of either table, except migration
-- `20261202072449_search_text_versions_spec`: the volatile default of its `token` column makes
-- Postgres rewrite the one cursor row of `search_text_versions_fill` to give it a token.
-- The migration estimated the table and its indexes at about 2 GB, growing by 30 to 40 MB a day,
-- from production's counts at the time.
-- A read of production's `pg_total_relation_size` at 2026-12-02T06:59:16Z gave 3,673,063,424
-- bytes, and the total grew by about 160 MB a day between that read and one 11.8 hours before it.
-- With the spec vector pass, the growth is predicted, not measured, to fall to about 134 MB a day
-- at 2026-12-01's versions, once new rows have used the space the pass's first sweep frees.
-- A filled table of that size is far above the census's 1 GiB limit, so the census refuses a later
-- migration that names it unless the census admits every statement of that migration.
-- A change to its shape is a new table that the fill writes again.
-- The cursor row's `rules` holds the lowest version of the event rules that wrote the rows up to
-- the cursor: each batch keeps the lower of its own version and the one stored, so a newer build
-- that takes the hold after an older one does not hide the older one's events.
-- Version 2 reads, besides version 1's, `message.edited`, `comment.deleted` and `message.deleted`,
-- and takes a cut post body from the post's body history (`post_body_history`).
-- A version 1 fill that runs beside a version 2 build during a roll passes over the events of
-- those three types and reads a cut body from a post's row after a later edit or delete changed
-- it; and it lowers `rules` to 1.
-- So a batch of version 2 that finds `rules` below 2 reads again before it writes past the cursor
-- (`textversions`' `rereadBatch`), in batches bounded as the fill's are, each after the pause and
-- before the rest:
-- every event of the three types up to the cursor, decided against the row its post held just
-- before it, each version written unless the table holds it;
-- and each row of a post with a later edit or delete whose body its event cut and that was read
-- from another source than the post's body history, written again as version 2 decides it.
-- Its last batch raises `rules` to 2, and only it does: a re-read stopped before then, or a later
-- version 1 batch that lowers `rules` again, has the next version 2 batch read again from the
-- log's first event, which writes nothing twice.
-- Only a build with version 2 writes an event of the three types, so every one in the log was
-- written by the roll that brought them or later, and the re-read misses none.
-- Its read takes the events of the types that change a post's text through
-- `events_post_text_changes` (20261121160853), under a batch's statement time.

create table search_text_versions (
    kind text not null check (kind in ('issue', 'comment', 'message', 'ask')),
    id text not null,
    issue_key text,
    project_key text not null,
    event_id bigint not null,
    event_seq integer not null,
    started_at timestamptz not null,
    body text not null,
    body_from text not null check (body_from in ('event', 'row', 'blocks', 'history', 'cut')),
    spec_artifact_id uuid,
    spec_version integer,
    search tsvector not null,
    primary key (kind, id, event_seq)
);

create index search_text_versions_item_start on search_text_versions (kind, id, started_at) include (event_seq);

create index search_text_versions_search on search_text_versions using gin (search) with (fastupdate = off);

create table search_text_versions_fill (
    id smallint primary key check (id = 1),
    event_id bigint not null,
    event_at timestamptz,
    reach timestamptz,
    holder uuid,
    rules smallint not null,
    updated_at timestamptz not null default now()
);
