-- replaces: 20261206140000_refs_store_forms_owed.up.sql sha256:7c2d9a3206184465193f448c815d06a5012b908a0f69d55e2cd6eccd7ba8f229
-- replaces: 20261206140000_refs_store_forms_owed.up.sql sha256:a9d8b3bb9cb42b150cc2a9cd39158154e2441d7f856c6af245eddd335a1f7c83
-- replaces: 20261206140000_refs_store_forms_owed.up.sql sha256:2a55b85856d6c6531599c483d2ea3a39f9971606d922e4de6a8d6f5ed6080376
-- kept for one release: store-forms-ref-repair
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
