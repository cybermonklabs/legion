-- replaces: 20261206140000_refs_store_forms_owed.up.sql sha256:7c2d9a3206184465193f448c815d06a5012b908a0f69d55e2cd6eccd7ba8f229
-- 20261206140000_refs_store_forms_owed.up.sql
-- The queue of text owed an index with the reference forms this release adds for a node the store
-- names by its own id: `dispatch://lens/<uuid>`, `dispatch://risk/<uuid>`,
-- `dispatch://constraint/<uuid>`, `dispatch://interaction/<uuid>`, `dispatch://lens_kind/<slug>`
-- and a lens's finding, `dispatch://lens/<uuid>#b-<id>`. The release before reads none of them, so
-- its index of a text that holds them deletes their edges: its block pass deletes every block edge
-- of the text that is not one of its own pairs, whatever its kind.
--
-- A queue of its own rather than a row of 20261117025900's refs_forms_owed or of 20261126040000's
-- refs_decisions_forms_owed, which that release drains and clears too. That delete owes
-- refs_forms_owed the text (20261117025906-20261117025910), and the release before settles that
-- row as soon as it has indexed the text itself, in the transaction that deleted the edges;
-- 20261126040100's trigger relays the row its settle deletes into refs_decisions_forms_owed, and
-- it clears that row in the statement after its settle. So neither table keeps a row for a build
-- that reads these forms to find. 20261206140100's trigger relays each row a delete from
-- refs_forms_owed removes into this table too, which the release before neither reads nor writes,
-- and this release deletes the row a settle of its own relays in a statement after the delete, in
-- every transaction that indexed the source's whole text (refs.queueSettleSourceOwed). So a row
-- stays owed until a build that reads these forms has indexed that text itself, and only a settle
-- by a build that does not clear this table leaves a source owed in it.
--
-- No `scope` kind, as refs_forms_owed has none: these forms change no `#id`.
--
-- Its own migration: it creates a table and its index and takes no existing table's lock, and the
-- migration after it holds one table's own (20261117025900's precedent).
-- kept for one release: store-forms-ref-repair
--
-- Migration `20261206140000_refs_store_forms_owed` creates `refs_store_forms_owed (kind, id,
-- enqueued_at)`, the queue of text owed an index with the reference forms this release adds for a
-- node the store names by its own id
-- — `dispatch://lens/<uuid>`, `dispatch://risk/<uuid>`, `dispatch://constraint/<uuid>`,
-- `dispatch://interaction/<uuid>`, `dispatch://lens_kind/<slug>` and a lens's finding,
-- `dispatch://lens/<uuid>#b-<id>` —
-- which the release before reads as no reference, so its index of a text that holds them deletes
-- their edges: its block pass deletes every block edge outside its own pairs, whatever its kind.
-- It has the columns of `refs_forms_owed` and the index (`refs_store_forms_owed_enqueued`), and no
-- `scope` kind.
-- It is a queue of its own because neither `refs_forms_owed` nor `refs_decisions_forms_owed` can
-- hold this debt:
-- the release before settles a source's row of the first as soon as it has indexed the text
-- itself, in the transaction that deleted the edges, and clears the row that settle relayed into
-- the second in the statement after it, so nothing in either says the text was indexed without
-- them.
-- A row stays in the new queue until a build that reads these forms has indexed that text itself.
-- It creates a table and its index and touches no row, and the release before neither reads nor
-- writes them; its census answers `0`.

create table refs_store_forms_owed (
  kind text not null check (kind in ('comment', 'ask', 'message', 'artifact')),
  id uuid not null,
  enqueued_at timestamptz not null default now(),
  primary key (kind, id)
);
-- The index the drain reads through, on the whole order it reads in (refs.ListOwedAfter, `order
-- by enqueued_at, kind, id limit $1`), as refs_decisions_forms_owed_enqueued is made: a pass sorts
-- nothing, and the read past a cursor bounds the index scan with the cursor on all three columns.
create index refs_store_forms_owed_enqueued on refs_store_forms_owed (enqueued_at, kind, id);
