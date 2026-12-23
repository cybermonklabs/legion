-- replaces: 20261104010400_embedding_window_states.up.sql sha256:b901992dc89042fd504dc5b411f3657e2c57c31462099a8c937ea20927419c9a
--
-- 20261104010400_embedding_window_states.up.sql — the block state each owner's windows were
-- written from.
--
-- INFRA-370 moves meaning search onto windows of an owner's blocks (20261102233625). When this
-- migration was written, the block-index tick's window arm gave windows to every owner that held
-- none (docs.windowDrift), which was every owner written before that change. That test could not
-- see the one case a rolling deploy makes: the release before this one re-indexes an owner's
-- blocks on an edit and writes no window, and this release's migrations drop the triggers that
-- would have noticed. Such an owner keeps the windows of its old text - a hit's covers can name
-- blocks it no longer holds, and the tick then deletes the whole-text row standing behind those
-- windows - and that arm would pass over it for ever, because it does hold windows.
--
-- This table is what the arm read instead when this migration shipped: one row per owner whose
-- windows were written, with the state its blocks were in when they were (refs.writeWindows
-- writes it in the same transaction as the windows). A document's state is the version its
-- blocks are indexed at (document_block_versions.version), an item's the sum of the body they
-- were split from (comment_block_state, message_block_state and ask_block_state's body_sha256) -
-- in each case the value the older build does move when it re-indexes blocks. An owner whose
-- state was not the one its windows carried, and one with no row at all, was an owner the arm
-- windowed again. Since 20261107194001 (items) and 20261108070000 (documents) the arm instead
-- lists the owners whose windows_owed_at marker stands. refs.writeWindows still writes this
-- table, and the server reads none of it back; refs' itemBlockState and documentBlockState name
-- the readers left and why the write stays.
--
-- The owner key is the windows' own: a document's artifact id, "<kind>/<uuid>" for a comment, a
-- message or an ask, the part of an embeddings window id before its #. There is no foreign key
-- to any of them: one key column cannot reference four tables, and the window rows themselves
-- hold none either, so deleting an owner's row deletes nothing here. A document's removal
-- deletes its windows and its row here (api's artifactRemovalClears). A comment's or a message's
-- delete keeps the item's row, deletes its windows and writes its row here again with the state
-- of the emptied body (refs.TombstoneItem).
--
-- A new table no earlier release names: nothing existing is read or rewritten, it takes no lock
-- on any existing table (its ACCESS EXCLUSIVE is on itself, for the moment it is created), the
-- release before this one never names it, so it rolls
-- (`internal/dispatch/store/README.md`). Its
-- identifier is the UTC moment it was written, as `migrationid` requires of every migration past
-- the numbered series.
-- replaces: 20261104010400_embedding_window_states.up.sql sha256:23347fd8428d60a3847e9c3f8beb09e7a037bc3d4fc60e745dad46cd4c58b718
-- replaces: 20261104010400_embedding_window_states.up.sql sha256:185cb7f7681ea1ae0c2474cb90843a2a32f2b35af8d17bc858ac1a49c344aefd
create table embedding_window_states (
  kind text not null check (kind in ('document_block', 'comment_block', 'message_block', 'ask_part')),
  owner_key text not null,
  block_state text not null,
  written_at timestamptz not null default now(),
  primary key (kind, owner_key)
);
