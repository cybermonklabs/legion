-- replaces: 20261126040000_refs_decisions_forms_owed.up.sql sha256:80aebc72d4f35807bf2287ef242546d62a57e519fb549a2d5dd91290e220957d
-- replaces: 20261126040000_refs_decisions_forms_owed.up.sql sha256:08969810f30da0c7e7d407406237cd02c37230f4fb6a1e73dfb101a74d78b476
-- replaces: 20261126040000_refs_decisions_forms_owed.up.sql sha256:c7739224f1192c666f836610c1a8fc63f84e77fe61625a92cf165216049a09a1
-- kept for one release: decisions-ref-repair
create table refs_decisions_forms_owed (
  kind text not null check (kind in ('comment', 'ask', 'message', 'artifact')),
  id uuid not null,
  enqueued_at timestamptz not null default now(),
  primary key (kind, id)
);
-- kept for one release: decisions-ref-repair
create table refs_decisions_forms_seed_owed (
  kind text not null check (kind in ('comment', 'ask', 'message', 'artifact')),
  id uuid not null,
  enqueued_at timestamptz not null default now(),
  primary key (kind, id)
);
-- The indexes the drain reads through, on the whole order it reads in (refs.ListOwedAfter, `order
-- by enqueued_at, kind, id limit $1`): the seed gives every row of the corpus one enqueued_at, so
-- an index on that column alone would leave each pass sorting the entire backlog before its limit
-- could cut it (refs_forms_owed_enqueued's reason).
create index refs_decisions_forms_owed_enqueued on refs_decisions_forms_owed (enqueued_at, kind, id);
create index refs_decisions_forms_seed_owed_enqueued on refs_decisions_forms_seed_owed (enqueued_at, kind, id);
