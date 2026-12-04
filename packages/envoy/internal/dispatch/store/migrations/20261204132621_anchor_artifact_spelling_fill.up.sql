-- 20261204132621_anchor_artifact_spelling_fill.up.sql — how far the one rewrite of the legacy
-- document spellings in anchors has got, and nothing else: one row holding the rows it has
-- rewritten and whether it is finished.
--
-- An anchor names its document in anchor->>'artifact_id'. Every release from migration
-- 0148_asks_anchor_artifact_id on writes that id in the canonical spelling - lower case,
-- hyphenated, no braces - and every reader of a document's anchors finds its rows by comparing
-- that text with the document's id (docs' anchoredOn). A release before 0148 could store an
-- upper-case, braced or unhyphenated spelling of the same id, which casts to the same uuid and
-- which no text comparison matches. Such a row is outside every reader of its document's
-- anchors: its mark is never refreshed, an upload never carries it, and the settlement's sweep
-- does not see it. The rewrite gives each of those rows the canonical spelling of the id it
-- already names, after which every reader finds it.
--
-- The pass is docs.Service.FillAnchorArtifactSpellings, which the boot starts in the background
-- in committed transactions of one row each, under the lease anchor-artifact-spelling-fill
-- (api.RunAnchorArtifactSpellingFill, cmd/dispatch/main.go), so one process of a roll rewrites
-- and the other skips, and this migration is the one row it records its counts in, as
-- 20261109120100 is for the embeddings project_key fill.
--
-- The route is a background pass and not a statement of this migration because the pre-deploy
-- census refuses a migration whose census answers non-zero (../../../../cmd/dispatch/README.md,
-- "Pre-deploy census"), and a census counts every row its migration would rewrite. A rewrite
-- written here would therefore stop the deploy of every deployment that holds one such row,
-- which is the deployments this change exists for. The size limit would admit it - comments was
-- 110 MiB at the census of 2026-10-30, under pgmigrate.CensusTableLimit's 1 GiB - but the count
-- would not. The pass also takes each row's owner lock and rewrites it in a transaction of its
-- own, as every other serving writer of a comment or an ask row does, which one statement of a
-- migration cannot do.
--
-- The counts are the whole rewrite's and not one invocation's: each row's own transaction adds
-- that row to the count of its table here, so a process stopped mid-pass leaves the next one the
-- rows it had already rewritten, and the line the finishing pass logs reports the rewrite
-- entire. started_at is when the first pass over this database began, so that line reports how
-- long the whole rewrite took across a restart as well. done is what an ordinary boot reads and
-- stops on, so a boot after the rewrite has finished costs this one row and no read of comments
-- or asks at all.
--
-- One row, as 20261109120100's cursor is one row, and the same singleton primary key keeps it
-- one.
--
-- This migration creates one table and inserts its one row. It reads no other table, takes no
-- lock that grows with any table, and commits in milliseconds; its census answers 0.
create table anchor_artifact_spelling_fill (
  singleton boolean primary key default true check (singleton),
  comments bigint not null default 0,
  asks bigint not null default 0,
  started_at timestamptz,
  done boolean not null default false
);
insert into anchor_artifact_spelling_fill default values;
