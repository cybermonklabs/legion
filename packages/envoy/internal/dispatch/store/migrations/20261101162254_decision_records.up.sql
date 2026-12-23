-- replaces: 20261101162254_decision_records.up.sql sha256:6c33bdd10e9fdd277a1f1f2a6dbe2422739dc16ad6b6a78a33f5dae67b428f51
-- replaces: 20261101162254_decision_records.up.sql sha256:0bfd94caf6bbc620c56b485aeced229054909ca2d51c49431c8fb123cc27fe13
--
-- Decision records on the block graph: decision_keeps, which a Keep of a decision writes, and
-- user_document_reads, the read mark the Spec tab writes.
--
-- decision_keeps is one row per kept decision. It holds the decision's block: a `decision` block
-- of any document of the issue or, until the decisions step retires it, the heading block of a
-- section of the issue's decisions document. At this migration's release it was always such a
-- heading of the issue's decisions.md. It also holds the sum of the decision's text at the
-- last Keep, and the changed_version the decision then stood at. The key is the block rather than
-- the person, because Keep records that the decision has been reviewed and not who reviewed it: a
-- second person's Keep moves the row, and kept_by and kept_at say who last did. The body's comment
-- "the decision's heading block" on block_id in the create of decision_keeps is out of date:
-- block_id names either kind of decision block above.
--
-- The sum, not the version, is what tells a kept decision from one waiting for review again. For
-- a section heading, changed_version is the greatest version the block index records for one of
-- the section's blocks (docs' sectionChangedVersion). A version that removes a block from the
-- section, or moves a block into or out of it, changes the section's text but not the version of
-- any block the section holds, so changed_version need not move. The sum covers all three, since
-- it is taken over the section's text as a whole. For a `decision` block, changed_version is the
-- version that last changed the decision's own words, and the sum is taken over those words,
-- without the readings the decision closes with (refs.DecisionWords). Words that change and then
-- change back move that version and not the sum. changed_version is kept beside the sum for the
-- version a reader sees.
--
-- user_document_reads is one row per person per document: the version they last read. The Spec
-- tab marks each block that changed since it, so it is keyed on the person as the per-issue and
-- per-agent read state are (user_issue_state, user_agent_read), and login holds the canonical
-- lowercase email every identity names a person by (model.CanonicalLogin).
--
-- Two new tables: the release before this one neither reads nor writes either, nothing existing
-- is read or rewritten, and no stored row can violate them, which is what a rolling update
-- requires of a migration (`internal/dispatch/store/README.md`). Each foreign key takes SHARE ROW
-- EXCLUSIVE on artifacts, which holds off writes to artifacts until the migration commits, as
-- document_edit_notices' does (0129). The runner's first lock on artifacts
-- (pgmigrate.FirstLockTables) conflicts with its vacuum and not with its reads or writes.
create table decision_keeps (
  artifact_id uuid not null references artifacts(id) on delete cascade,
  block_id text not null,          -- the decision's heading block
  text_sha256 text not null,       -- the decision's whole text when it was kept
  changed_version integer not null,
  kept_by text not null,
  kept_at timestamptz not null default now(),
  primary key (artifact_id, block_id)
);
create table user_document_reads (
  login text not null,
  artifact_id uuid not null references artifacts(id) on delete cascade,
  version integer not null,
  read_at timestamptz not null default now(),
  primary key (login, artifact_id)
);
