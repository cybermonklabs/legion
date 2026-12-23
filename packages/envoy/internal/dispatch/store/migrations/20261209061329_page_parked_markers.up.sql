-- 20261209061329_page_parked_markers.up.sql
-- replaces: 20261209061329_page_parked_markers.up.sql sha256:5ca6c6fc0145b4e283b394329ebbc9911853651980ab34d47b0bb98d246f8e47
-- replaces: 20261209061329_page_parked_markers.up.sql sha256:e9772aa06374106106983bd103cd1c130ffec98cc4e067a223e8c1292d079d28
--
-- The parts of a page's document updates that a room holds back until the edit they build on
-- arrives, kept beside the stored bytes so a later read lands them only through the room's check
-- of what a page inserts, and the Yjs clients whose such parts that check refused.
--
--   doc_guarded_ranges
--                      one row per clock range of a page's structs that a room guarded: the Yjs
--                      client, as the bits of its uint64 id in a bigint, the range's first clock
--                      and its length, and version, the doc_updates row that stored them
--                      (docs.PgVersioned.AppendGuardedUpdate inserts both in one transaction).
--                      A range names the smallest stored row at or above its version: a compaction
--                      of either build folds the rows at or below its point into the point's row
--                      and deletes the rest, so that row still holds the bytes. Every read of the
--                      stored rows but a compaction's reads these in the snapshot it reads the
--                      rows in, takes the named ranges out of the named rows and lands them only
--                      through the check (docs.guardedCuts). A compaction reads the rows without
--                      them and folds the marked bytes into the point's row with the rest. The
--                      append that stores a commit landing them moves the landed bytes out of the
--                      named rows, leaving a skip, and deletes their rows, in its own transaction
--                      (docs.landedGuardRewrites); a refusal deletes the rows of the clocks it
--                      refuses (docs.PgVersioned.RefuseGuarded); a rebuild, a prune and a
--                      deletion of the room's stored history (docs.PgVersioned.Delete) delete them
--                      with the history they mark.
--
--   doc_refused_clients
--                      one row per document and Yjs client whose guarded part the check refused,
--                      with the first clock refused and the check's cause. The first process to
--                      insert it (on conflict do nothing) takes every struct of the client at or
--                      past that clock out of every doc_updates row, doc_checkpoints.state and
--                      doc_snapshots.state of the document, in the same transaction, under the
--                      document's advisory lock; a later append under that lock stores none of
--                      those clocks. No statement deletes a row.
--
-- A row of either table goes with the artifacts row it names (on delete cascade).
--
-- Both tables are new: the release before this one neither reads nor writes them, and loads,
-- compacts and serves the stored rows as it did, a page's held-back structs among them, so it
-- serves beside this one while the release rolls. Neither holds a credential.
--
-- The way back is an image rollback alone. By hand, with no process of this release serving, the
-- block below also takes the schema back: an earlier build then lands every held-back part it
-- loads as it did, and the last statement makes this release apply this migration again at its
-- next boot with DISPATCH_MIGRATE_STEP off, or its next `envoy-dispatch migrate` with it on.
--
-- drop table doc_refused_clients;
-- drop table doc_guarded_ranges;
-- delete from schema_migrations where version = 20261209061329;
create table doc_guarded_ranges (
    artifact_id uuid not null references artifacts(id) on delete cascade,
    version bigint not null,
    client bigint not null,
    clock bigint not null,
    length bigint not null,
    primary key (artifact_id, version, client, clock)
);

create table doc_refused_clients (
    artifact_id uuid not null references artifacts(id) on delete cascade,
    client bigint not null,
    from_clock bigint not null,
    cause text not null,
    refused_at timestamptz not null default now(),
    primary key (artifact_id, client)
);
