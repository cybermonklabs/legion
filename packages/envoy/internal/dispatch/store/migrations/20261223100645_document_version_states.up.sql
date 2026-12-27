-- 20261223100645_document_version_states.up.sql
--
-- What a document's latest version records of the Yjs state its text was rendered from, so a room
-- loaded from stored state ahead of that version finds the top-level blocks that changed since it
-- without rendering or measuring the others, and keeps the version's parser totals
-- (document_version_totals) by the delta of those blocks alone (docs.totalsAheadOf). One row for
-- each document, so a document keeps one delete set, not one for each version: every version write
-- that records a state writes it over the row of an earlier version, and leaves the row of a later
-- one as it is (docs.storeVersionState).
--   artifact_id         the document, whose delete takes this row with it.
--   version             the number of the version the row records: the latest one whose write
--                       recorded a state. A load reads the row only where this is the document's
--                       latest version.
--   renderer_version    the renderer version of the build that wrote the row
--                       (pmdoc.RendererVersion): the boundaries and flags below are that
--                       renderer's, so a build reads only the rows its own renderer wrote.
--   state_vector        the Yjs state vector of the state the version rendered.
--   delete_set          that state's delete set (ygo's encoded IDSet).
--   block_ends          each top-level block's end in the bytes of the version's stored text, the
--                       separator after it excluded, as unsigned varints of the difference from
--                       the end before it: a changed block's old bytes are cut from the stored
--                       text with them (versions.TextCuts).
--   spread_blocks       the ordinals of the top-level blocks holding a list or list item that holds
--                       no spread (pmdoc's blockUnheldSpread), as unsigned varint differences: a
--                       record measured from such a block's bytes alone does not count the spread
--                       its version's totals count.
--   transformed_blocks  the ordinals of the top-level blocks whose stored text is not the rendering
--                       of the state's block (a writer's transform between the two), encoded as
--                       spread_blocks is: a load ahead of the version counts them as changed.
--   render_flags        what the version's render says of every block at once (pmdoc's
--                       versionFlags): whether each block's bytes read alone, and whether a block's
--                       bytes depend on the blocks before it. A load declines a version whose flags
--                       say its blocks' bytes cannot stand alone, with that render's own cause.
--   written_at          the start of the transaction that wrote the row (now()).
--
-- A document whose latest version was written before this table existed has no row of that
-- version, and nothing can rebuild one: a load ahead of such a version takes the whole path with
-- the cause "no version state".
--
-- A new table: nothing existing is read, locked or rewritten, and the release before this one
-- neither reads nor writes it, so it rolls beside this one (cmd/dispatch/README.md, "Database
-- migrations"). Rolling back past it is an image rollback alone: an earlier build ignores the
-- table.
create table document_version_states (
    artifact_id uuid primary key references artifacts (id) on delete cascade,
    -- version and renderer_version hold small integers, as the columns they mirror do, and
    -- render_flags one byte of flags.
    -- squawk-ignore prefer-bigint-over-int
    version integer not null,
    -- squawk-ignore prefer-bigint-over-int
    renderer_version integer not null,
    state_vector bytea not null,
    delete_set bytea not null,
    block_ends bytea not null,
    spread_blocks bytea not null,
    transformed_blocks bytea not null,
    -- squawk-ignore prefer-bigint-over-smallint
    render_flags smallint not null,
    written_at timestamptz not null default now()
);
