-- Add search upkeep state without changing what the release before reads or writes.
-- embedding_queue keeps waiting text and retry state away from the stored vector. The due,
-- waiting-age and owner indexes serve the embedder, coverage reads and whole-owner deletion.
create table public.embedding_queue (
  kind text not null,
  id text not null,
  text_snapshot text not null,
  content_hash text not null,
  covers text[],
  project_key text,
  -- The retry counters keep embeddings' integer type: activation copies them from there, and the
  -- release before still counts there during a roll and after a rollback.
  -- squawk-ignore prefer-bigint-over-int
  attempt_count integer not null default 0,
  -- squawk-ignore prefer-bigint-over-int
  confirmed_failures integer not null default 0,
  next_attempt_at timestamptz not null default now(),
  dead boolean not null default false,
  dead_model text,
  pending_since timestamptz not null default now(),
  primary key (kind, id)
);
create index embedding_queue_due on public.embedding_queue (next_attempt_at, kind, id) where not dead;
create index embedding_queue_waiting on public.embedding_queue (kind, dead, pending_since)
  where text_snapshot ~ '[^[:space:]]';
create index embedding_queue_owner on public.embedding_queue (kind, split_part(id, '#', 1));

-- embedding_queue_dead_model is the index of the covered kinds' dead items, keyed by the identity
-- each was confirmed dead under, so the coverage pass finds an item dead under another identity
-- from the first entry on either side of its own. The dead arm of embedqueue's foreignRows asks
-- three probes of it, its first entry below the identity, its first above it and its first with no
-- dead_model, each one descent of the index, as the vector arm asks of
-- 20261204071104_embeddings_vector_model on embeddings. The key is dead_model alone, so one descent
-- answers a side for every covered kind. The predicate is foreignRows' dead arm word for word: its
-- kinds (embedqueue's coverageKindsIn) and `dead`. The planner reads a partial index only where it
-- proves the predicate from the statement's own conditions, so a change to the covered kinds owes a
-- migration that builds the index again with them. An item is dead only once its text failed its
-- confirmed attempts, so the index holds those items alone. The table is new and empty when the
-- index is made, so the build needs no concurrent form and takes no lock on an existing table.
create index embedding_queue_dead_model on public.embedding_queue (dead_model)
  where kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part') and dead;

-- Marks describe a committed source change until the worker folds it into the base. Keep the
-- shared shape and source index for the separate keyword worker. Live rows stay near zero;
-- vacuum after 10,000 dead rows regardless of the size of the table.
create table public.search_upkeep_marks (
  id bigint generated always as identity primary key,
  xid xid8 not null default pg_current_xact_id(),
  written_at timestamptz not null default now(),
  source text,
  kind text,
  key text,
  items bigint,
  title text,
  -- spec_version is artifact_versions.number, an integer, in the shared shape above.
  -- squawk-ignore prefer-bigint-over-int
  spec_version int,
  version_id uuid
) with (autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 10000);
create index search_upkeep_marks_source on public.search_upkeep_marks (source, id);

-- The base counts and last applied issue classes. The partial indexes find the oldest lacking
-- issue without scanning the current ones or the issues that have no text to embed.
create table public.search_upkeep_counts (
  kind text not null,
  model text not null,
  matched boolean not null,
  dead boolean not null,
  items bigint not null,
  primary key (kind, model, matched, dead)
);
create table public.search_upkeep_issues (
  key text primary key,
  has_text boolean not null,
  matched boolean not null,
  model text not null,
  dead boolean not null,
  waited_since timestamptz not null
);
create index search_upkeep_issues_unmatched on public.search_upkeep_issues (dead, waited_since)
  where has_text and not matched;
create index search_upkeep_issues_matched on public.search_upkeep_issues (dead, model, waited_since)
  where has_text and matched;

-- Retain markdown for an unapplied mark only when its source version is replaced or removed.
create table public.search_upkeep_mark_texts (
  mark_id bigint primary key,
  markdown text
);

-- Record what each owed write enqueued, with its transaction and the time it wrote the text.
create table public.search_upkeep_enqueues (
  write_xid xid8,
  written_at timestamptz not null,
  kind text not null,
  id text not null,
  content_hash text not null,
  outcome text not null
);
create index search_upkeep_enqueues_written_at on public.search_upkeep_enqueues (written_at);

-- The single fleet-gate and age-fill row. Seed it on the new table, with marking on until a
-- process of the release before registers or a holder sees one already live.
create table public.search_upkeep_state (
  id boolean primary key default true check (id),
  activated_at timestamptz,
  older_seen_at timestamptz,
  holder uuid,
  marking boolean not null default true,
  ages_filled_at timestamptz,
  ages_cursor text[]
);
insert into public.search_upkeep_state (id) values (true);

-- The age index answers the oldest stored window under each foreign (or absent) model, without
-- walking any window whose newer text waits in the queue. Its predicate is no filter: every row has
-- one of these kinds (refs.WindowKinds). It keeps the index from serving a lookup by kind and id,
-- which names no literal kind. Without it a plan made while the table is nearly empty could take
-- this index for that lookup, and read every age of the kind for each window.
create table public.search_upkeep_window_ages (
  kind text not null,
  id text not null,
  model text,
  written_at timestamptz not null,
  primary key (kind, id)
);
create index search_upkeep_window_ages_model on public.search_upkeep_window_ages (kind, model, written_at)
  where kind in ('document_block', 'comment_block', 'message_block', 'ask_part');

-- An unindexed touch column and half-empty pages let a slot be updated without an index write.
-- The next migration seeds the slots; writers take them in slot order before reading each other.
create table public.search_upkeep_window_slots (
  -- A slot is 16 bits: search_upkeep_slot masks its hash with 65535.
  -- squawk-ignore prefer-bigint-over-int
  slot int primary key,
  touched bigint not null
) with (fillfactor = 50);

-- A database can run 20261224052013, which grants the read role these columns where the tables
-- stand, before this migration, so this one grants them too. Where the role does not exist yet,
-- 20261224052013 makes it and grants them.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  grant select (attempt_count, confirmed_failures, content_hash, covers, dead, dead_model, id, kind,
    next_attempt_at, pending_since, project_key, text_snapshot)
    on public.embedding_queue to dispatch_reader;
  grant select (dead, items, kind, matched, model) on public.search_upkeep_counts to dispatch_reader;
  grant select (content_hash, id, kind, outcome, write_xid, written_at)
    on public.search_upkeep_enqueues to dispatch_reader;
  grant select (dead, has_text, key, matched, model, waited_since)
    on public.search_upkeep_issues to dispatch_reader;
  grant select (mark_id, markdown) on public.search_upkeep_mark_texts to dispatch_reader;
  grant select (id, items, key, kind, source, spec_version, title, version_id, written_at, xid)
    on public.search_upkeep_marks to dispatch_reader;
  grant select (activated_at, ages_cursor, ages_filled_at, holder, id, marking, older_seen_at)
    on public.search_upkeep_state to dispatch_reader;
  grant select (id, kind, model, written_at) on public.search_upkeep_window_ages to dispatch_reader;
  grant select (slot, touched) on public.search_upkeep_window_slots to dispatch_reader;
end
$$;
