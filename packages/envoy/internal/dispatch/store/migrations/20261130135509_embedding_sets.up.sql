-- 20261130135509_embedding_sets.up.sql — the catalog of vector sets, the store of every set but the
-- one embeddings holds, the counts and owed marks of that store, and the issue triggers that write
-- it (dispatch://INFRA-5538, RC4).
--
-- Why it exists. Search reads one set of vectors: one embedder identity, one text version, one size.
-- A next set (another model, another size, or the context text of version 2) is filled beside the
-- current one while the current one serves, and search moves to it only when it is whole. The
-- embeddings table cannot hold a second set: its key is (kind, id), its column is vector(1536), a
-- new unique index on a table above 1 GiB is refused by the census, and its queue, its coverage
-- pass and its count triggers act on every row it holds. So embeddings keeps the set main reads,
-- text version 1 at 1,536 dimensions, with every statement of main byte for byte, and every other
-- set lives in embedding_set_rows, which embedding_sets names.
--
-- The tables:
--
--   - embedding_sets, the catalog: one row per set. store is 'embeddings' for the set embeddings
--     holds, whose identity is null, since the identity of its vectors is embedder_active's
--     (20261101030538) as on main, and 'embedding_set_rows' for every other set, named by its
--     identity (embed.Embedder.Identity) and its text version. At most one row is ever of the
--     embeddings store, and one live row (dropped_at null) of the new store for each identity and
--     text version. dimension is the set's size, 1 to 2,000, the sizes pgvector's HNSW index takes.
--     marked_at, issues_filled_at and filled_at are the steps of a set's fill and dropped_at its
--     drop; whether a set's indexes stand is read from pg_index each time (vectorsets.Indexed) and
--     never stored, so a set restored from a night is not read before its indexes exist. named_at
--     is the last time a process's registration (vectorsets.Register) took the row: a process
--     records the sets it names (server_processes.vector_set_ids) only when the registry admits
--     it, later in its boot, and the drop (vectorsets.Drop) keeps a set named so lately, whatever
--     the registry says yet.
--   - embedding_set_rows, the rows of every set of the new store: embeddings' queue columns, keyed
--     by (kind, id, set_id), with no model and no dead_model, since the set fixes the identity, and
--     an embedding of no fixed size, which each reader and the commit cast to the set's size. The
--     queue's B-tree indexes are built here on the empty table, each with the predicate of its
--     embeddings counterpart word for word (embeddings_pending of 0072, embeddings_window_owner of
--     20261102233630, and the two "since" indexes of 20261124011835 and 20261124011836). The key
--     and embedding_set_rows_window_owner take the columns of embeddings_pkey, (kind, id), and of
--     embeddings_window_owner, (kind, split_part(id, '#', 1)), with set_id after them, so that the
--     planner prices a read of one kind through them as it prices main's read of embeddings: a
--     leading set_id has a correlation of 1 while the table holds one set, which makes the planner
--     price the heap reads as sequential and take plain index scans that read the same heap pages
--     again. The other queue indexes, embedding_set_rows_pending and the two "since" indexes, keep
--     their counterpart's key led by set_id, less model, which this table has none of, since no
--     meaning arm can prove their predicates. All of them serve every set, as does the coverage
--     route's index of an issue's oldest wait for its vector
--     (embedding_set_rows_issue_unembedded_since, the window kinds' unembedded_since index's
--     predicate for the issue, led by set_id too), which embeddings has no counterpart of, since
--     the issue's counts there are search_coverage_issues'. embedding_set_rows_set, on set_id
--     alone, serves the reads that name a set and nothing else: the drop's (vectorsets'
--     droppedSetsHoldingStorage and deleteSetRows) and the recount's (recountSet). The indexes the
--     meaning arms read are each set's own, built at run time, concurrently, by the index function
--     (vectorsets.IndexStatements), since a set's size is known only when a process names it.
--   - embedding_set_counts and embedding_set_count_deltas, the counts of each set of the new store,
--     as 20261124011834's search_coverage_counts and search_coverage_deltas are embeddings', of the
--     classes (set_id, kind, matched, dead): a row is an item when its text has something to embed
--     (embedqueue's somethingToEmbed), and matched when it holds a vector of its current text. The
--     statement triggers below exist before the table's first row, so a set's counts are exact from
--     its creation and need no fill. A load that fires no trigger (a restore of a night) leaves a
--     set with no counts row, and the boot recounts such a set before any count of it is read
--     (vectorsets.RecountUncounted).
--   - embedding_windows_owed, the owed marks of a set of the new store: an owner (a document by its
--     artifact id, a comment, a message or an ask by its window owner key, refs'
--     ItemKind.WindowOwnerKey) whose windows the set is owed, with a generation from the table's
--     identity sequence, which each new mark of the same owner takes again, so the window writer
--     that read a mark deletes exactly the mark it read and one made after its read survives. A
--     mark writes no item state table, so it adds no writer to the owner-lock census
--     (api/item_writer_census_test.go).
--
--     The mark order. Every statement that takes rows of embedding_windows_owed takes them in one
--     order, (set_id, kind, owner_key), the table's key: the window write's lock of the marks it
--     read before it deletes them (refs' windowsStatement), the settle's lock of the marks of a
--     retired document that holds no block index before it deletes them
--     (refs' settleUnindexedDocumentWindowsStatement), the inserts of a retitle
--     (embedding_windows_owe_issue), of a rename (api's renameArtifactTo), of the backfill
--     (refs.MarkSetWindowOwners) and of the trigger on the state tables (embedding_windows_owe),
--     and the locks before embedding_windows_forget's delete and a dropped set's mark delete
--     (vectorsets' deleteSetMarks). Each of them waits for a mark
--     another transaction holds - a lock of the row, or the transaction that inserted the key -
--     only while it holds no mark later in that order, so no two of them wait on each other: a
--     window write deleting an owner's marks of two sets and a retitle renewing the same two would
--     otherwise each hold one and wait for the other, and Postgres would fail one of them. A
--     delete takes its rows in no set order, so each delete locks its rows in this order first,
--     with a select of them ordered by the key, for update.
--
--     The trigger on the state tables marks one owner a row, so a statement that sets
--     windows_owed_at on several owners takes their marks in the order it writes their rows, which
--     is not the mark order: an update takes its rows in no set order, and the trigger takes an
--     owner's marks of every set before the next owner's. A runtime statement that does - the
--     restore of an issue's withdrawn asks (docs.WriteRestoredAsks) and of decided asks' wordings
--     (docs' restoreWordings), whose updates of asks mark each ask through asks_item_blocks_owed
--     (item_blocks_owe) - first takes the marks of the owners it is about to mark, in its own
--     transaction, in the mark order (embedding_windows_owe_owners), so each mark the trigger then
--     writes is one the transaction holds already and waits for nobody. Such a statement takes
--     the marks before the state rows, the order no live writer of one item takes them in, so it
--     may take no owner's state row that a live writer holds while it waits: these two write
--     asks the writer of one ask never writes, the asks of an issue being restored. A statement
--     over every item of a kind writes the rows in the order of their ids instead, which for one
--     kind is the order of their owner keys, and leaves the marks to the trigger
--     (refs.RebuildAll): it takes each state row before that row's marks, as a live writer does,
--     and its marks in the mark order's last column.
--   - embedding_set_moves, the record of a move of search from one set to the next, at most one for
--     each pair, with the counts it was decided on (vectorsets.Move), which the coverage route
--     answers as its last_move.
--   - embedding_rate_limits, one token bucket per embedder identity, beside embeddings_rate_limit
--     (0078), which keeps serving the identity of the embeddings store, so the build before this
--     one still draws from it.
--   - server_processes.vector_set_ids, the sets a process names (processes.Register). It is null
--     in a row of a build before this one, which names the embeddings store's set.
--
-- The functions:
--
--   - embedding_issue_spec_runes, L: how many runes of an issue's spec its text at version 2 holds.
--     It is one constant, written here alone. INFRA-5538's harness measures the candidate lengths
--     through embedding_issue_text_at and chooses L, and its choice replaces this value. Until
--     then it is 30,000, within Cohere Embed v4's input as embed bounds it (embed.MaxInputRunes,
--     32,000 runes) less the longest key (21 runes: a project key of 10 and an issue number of 10,
--     with its hyphen), ": ", the longest title (contracts.IssueTitleMax, 1,000 UTF-16 units, which
--     is at most 1,000 runes) and the blank line: 32,000 - 21 - 2 - 1,000 - 2 = 30,975.
--   - embedding_issue_text_at(key, title, spec, spec_runes), an issue's text at version 2: the line
--     that names the issue as a passage's context names it (itemblocks.PassageContext's ownerLine,
--     "<key>: <title>"), a blank line, then the first spec_runes runes of the spec; the line alone
--     when that start holds nothing to embed.
--   - embedding_issue_text(version, key, title, spec), an issue's text at a set's text version:
--     version 1 is issue_embedding_text(title, spec) exactly, main's text, and version 2 is
--     embedding_issue_text_at at L. issue_embedding_text and issue_embedding_spec do not change, so
--     embedding_issue_sources and search_coverage_issues keep their meaning: the headers of
--     20261118011345 and 20261124011834 require emptying and refreshing them only when those
--     functions change.
--   - embedding_set_enqueue, the one write of a row of embedding_set_rows for one set, as
--     20261109120000's embeddings_enqueue_window writes embeddings: a write that leaves the text as
--     it was writes nothing, and a new text starts the row's attempts and its wait again.
--   - embedding_set_enqueue_window(set_id, kind, id, text, covers), one window into the one set of
--     the new store set_id names, with the owner's project resolved as embeddings_enqueue_window
--     resolves it. refs' window statement calls it for each set that is owed the owner's windows,
--     each with the window's text at that set's text version.
--   - embedding_set_enqueue_issue(key, title, spec), an issue's text into every live set of the
--     new store, each at the text of its own version. Its caller reads the spec, which it needs
--     for the embeddings store's text too, so the markdown is read and detoasted once a write.
--   - embeddings_enqueue_issue and embeddings_enqueue_issue_spec, the issue trigger functions of
--     0140 (and of 20261128062654, which made the second enqueue once for a statement of many
--     versions): each still calls embeddings_enqueue exactly as its last body does, then sends the
--     issue to every live set of the new store. A build before this one runs the same triggers, so
--     its issue writes reach every set while a release rolls. embeddings_enqueue_issue, which
--     0073's trigger runs on an update of the title too, then marks a changed title's owners
--     (embedding_windows_owe_issue).
--   - embeddings_enqueue and embeddings_enqueue_window, 20261109120000's two writers of embeddings,
--     each its body word for word behind one probe of the catalog: once the embeddings store's set
--     is dropped (vectorsets.Drop), neither writes a row, so neither the issue triggers, whichever
--     build's they are, nor refs' window statement put a row in embeddings again, and the table the
--     drop emptied stays empty. Until then, and with no catalog row of that store, each writes as
--     20261109120000's does.
--   - embedding_windows_owe, the trigger on comment_block_state, message_block_state,
--     ask_block_state and document_block_versions that marks an owner for every live set of the
--     new store whenever a write sets its windows_owed_at: so every write that owes an owner its
--     windows owes them in every set, whichever build made the write and whichever build clears
--     windows_owed_at. With no set of the new store it is one probe of the catalog's live index.
--   - embedding_window_owners_of_issue(key) and embedding_window_owners_of_document(artifact_id),
--     the owners whose windows' context at text version 2 names an issue's title, or a document's
--     name (itemblocks.PassageContext): the issue's documents, comments, messages and asks, and a
--     document with the comments and asks on it, each of them only where the window arm would take
--     it, which is an owner the block index has reached, as refs.DocumentsOwedWindows and
--     refs.ItemsOwedWindows read it (a document indexed at a version or holding a block, an item
--     whose state row holds a sum or that holds a current block). An owner the index has not
--     reached has no window to make current, and the index marks it when it reaches it.
--   - embedding_windows_owe_issue(key), the retitle's marks: each owner of
--     embedding_window_owners_of_issue, for every live set of the new store at text version 2, a
--     mark already there taking a new generation, so a window write that read the mark before the
--     retitle leaves it (refs' window statement deletes the generation it read). Nothing is marked
--     for a set at text version 1, the embeddings store's among them: such a set embeds main's
--     text, and main marks nothing on a retitle, so the current set's live answers do not move at
--     the merge (RC1 of dispatch://INFRA-5538). api's renameArtifactTo writes a rename's marks
--     for the same sets, of embedding_window_owners_of_document, in the statement that writes the
--     name.
--   - embedding_windows_forget, the trigger that deletes an owner's marks with its state row, which
--     goes only with the owner itself (on delete cascade): a removed document's marks would
--     otherwise stay, owed for ever to a set that no write can fill.
--   - embedding_windows_owe_owners(kind, owner_keys), the marks of the given owners for every live
--     set of the new store, in the mark order, which a statement that marks several owners
--     through the trigger takes first (embedding_windows_owed's "The mark order" above).
--
-- Every name the new bodies hold is written with its schema, and every function they call with
-- pg_catalog, as 20261124011834 writes its own: these functions run under the caller's
-- search_path. The two replaced trigger bodies keep 0140's own line, unqualified, for the
-- embeddings store, and embeddings_enqueue_issue_spec 20261128062654's probe of the document's
-- versions, unqualified too, with the spec it reads held in a variable the send to the new store
-- takes too, and the two replaced enqueue bodies keep 20261109120000's statements as they are.
--
-- What it locks. Each create trigger takes SHARE ROW EXCLUSIVE on its table and holds it to the
-- commit, and the alter table takes ACCESS EXCLUSIVE on server_processes: a read of the four state
-- tables waits for nothing, and a write of one of them, or a heartbeat of a server process, waits for
-- the migration to commit. The migration reads no row, so it holds those locks for as long as its
-- catalog writes take. The functions and the new tables come first, since they lock no existing
-- table, then the triggers in one fixed order, each table's two together, then server_processes
-- last, so the heartbeats wait the shortest. A writer that takes two of these tables in another
-- order closes a cycle with the migration while it holds one lock and waits for the next; the
-- lock_timeout below, 500 ms, is shorter than deadlock_timeout (1 s by default), so the migration
-- gives up first, as 20261124011834 says, having applied nothing, and pgmigrate applies it again.
--
-- Its bound. Each statement writes the catalog alone: a set of lock_timeout; create table, whose
-- identity columns make their own sequences; create index on a table this migration creates;
-- create function in plpgsql or sql; create trigger, which runs only on later writes; and an alter
-- table that adds a nullable column with no default. None reads a row, so each stays far inside the
-- five minutes the runner allows a statement of a transactional migration
-- (pgmigrate.MigrationStatementTimeout), whatever the size of the tables it touches.
--
-- Its column widths. A set's id is integer, and so are each set_id that names one and
-- server_processes.vector_set_ids: a set is registered once for each model, size or text version
-- Dispatch embeds with, a few in its life. text_version is smallint, held to 1 or 2 by its check,
-- and dimension integer, held to 2,000 by its. attempt_count and confirmed_failures are integer, as
-- the same columns of embeddings are, each counting one row's attempts. Squawk's
-- prefer-bigint-over-int and prefer-bigint-over-smallint are ignored on each of those lines.
--
-- During a roll and after one. The release before this one neither reads nor writes the new tables
-- or the new column, and the triggers are the database's, so its writes keep every set of the new
-- store as well. Rolled back past this release, the triggers stay: with no set of the new store
-- they write nothing, and with one they keep it whole for the release that reads it.
set local lock_timeout = '500ms';

create table public.embedding_sets (
  -- squawk-ignore prefer-bigint-over-int
  id integer generated by default as identity primary key,
  store text not null check (store in ('embeddings', 'embedding_set_rows')),
  identity text check (identity <> ''),
  -- squawk-ignore prefer-bigint-over-smallint
  text_version smallint not null check (text_version in (1, 2)),
  -- squawk-ignore prefer-bigint-over-int
  dimension integer not null check (dimension between 1 and 2000),
  registered_at timestamptz not null default now(),
  named_at timestamptz not null default now(),
  marked_at timestamptz,
  issues_filled_at timestamptz,
  filled_at timestamptz,
  dropped_at timestamptz,
  check ((store = 'embeddings') = (identity is null)),
  check (store <> 'embeddings' or (text_version = 1 and dimension = 1536))
);
create unique index embedding_sets_live on public.embedding_sets (identity, text_version)
  where store = 'embedding_set_rows' and dropped_at is null;
create unique index embedding_sets_embeddings_store on public.embedding_sets (store)
  where store = 'embeddings';

create table public.embedding_set_rows (
  -- squawk-ignore prefer-bigint-over-int
  set_id integer not null,
  kind text not null check (kind in ('issue', 'document_block', 'comment_block', 'message_block', 'ask_part')),
  id text not null,
  text_snapshot text not null,
  content_hash text not null,
  embedded_hash text,
  embedding vector,
  -- squawk-ignore prefer-bigint-over-int
  attempt_count integer not null default 0,
  -- squawk-ignore prefer-bigint-over-int
  confirmed_failures integer not null default 0,
  next_attempt_at timestamptz not null default now(),
  dead boolean not null default false,
  embedded_at timestamptz,
  created_at timestamptz not null default now(),
  pending_since timestamptz not null default now(),
  covers text[],
  project_key text,
  primary key (kind, id, set_id)
);
create index embedding_set_rows_pending on public.embedding_set_rows (set_id, next_attempt_at, kind, id)
  where embedded_hash is distinct from content_hash and not dead;
create index embedding_set_rows_window_owner on public.embedding_set_rows (kind, split_part(id, '#', 1), set_id)
  where kind in ('document_block', 'comment_block', 'message_block', 'ask_part');
create index embedding_set_rows_window_unembedded_since on public.embedding_set_rows (set_id, kind, dead, pending_since)
  where kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and (embedding is null or embedded_hash is distinct from content_hash);
create index embedding_set_rows_window_embedded_since on public.embedding_set_rows (set_id, kind, dead, pending_since)
  where kind ~ '^(document_block|comment_block|message_block|ask_part)$' and text_snapshot ~ '[^[:space:]]' and embedding is not null and embedded_hash = content_hash;
create index embedding_set_rows_issue_unembedded_since on public.embedding_set_rows (set_id, dead, pending_since)
  where kind = 'issue' and text_snapshot ~ '[^[:space:]]' and (embedding is null or embedded_hash is distinct from content_hash);
create index embedding_set_rows_set on public.embedding_set_rows (set_id);

create table public.embedding_set_counts (
  -- squawk-ignore prefer-bigint-over-int
  set_id integer not null,
  kind text not null,
  matched boolean not null,
  dead boolean not null,
  items bigint not null,
  primary key (set_id, kind, matched, dead)
);

-- The delta table's autovacuum settings are search_coverage_deltas' (20261124011834), for its
-- reason: each fold deletes every delta row it sees.
create table public.embedding_set_count_deltas (
  id bigint generated always as identity primary key,
  -- squawk-ignore prefer-bigint-over-int
  set_id integer not null,
  kind text not null,
  matched boolean not null,
  dead boolean not null,
  items bigint not null
) with (autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 10000);

create table public.embedding_windows_owed (
  -- squawk-ignore prefer-bigint-over-int
  set_id integer not null,
  kind text not null check (kind in ('document_block', 'comment_block', 'message_block', 'ask_part')),
  owner_key text not null,
  generation bigint generated always as identity,
  primary key (set_id, kind, owner_key)
);
-- The window arm's read of the owners a kind is owed in any set, in the order its batch pages by.
create index embedding_windows_owed_owner on public.embedding_windows_owed (kind, owner_key);

create table public.embedding_set_moves (
  -- squawk-ignore prefer-bigint-over-int
  from_set_id integer not null,
  -- squawk-ignore prefer-bigint-over-int
  to_set_id integer not null,
  moved_at timestamptz not null default now(),
  to_lacking bigint not null,
  to_failed bigint not null,
  from_failed bigint not null,
  primary key (from_set_id, to_set_id)
);

create table public.embedding_rate_limits (
  identity text primary key,
  tokens_available double precision not null,
  last_refill_at timestamptz not null default now()
);

-- L, the runes of an issue's spec its text at version 2 holds; the header says where the value
-- comes from and what replaces it.
create function public.embedding_issue_spec_runes() returns integer
language sql immutable parallel safe as $$
  select 30000
$$;

-- An issue's text at version 2: "<key>: <title>" (the key alone with no title, nothing with no
-- key), a blank line, and the first spec_runes runes of the spec, or the line alone when those
-- runes hold nothing to embed.
create function public.embedding_issue_text_at(key text, title text, spec text, spec_runes integer) returns text
language sql immutable parallel safe as $$
  select case when o.line = '' then s.part when s.part = '' then o.line else o.line || E'\n\n' || s.part end
  from (select case when coalesce(key, '') = '' then '' when coalesce(title, '') = '' then key else key || ': ' || title end as line) o,
       (select case when pg_catalog.left(spec, greatest(spec_runes, 0)) ~ '[^[:space:]]'
                    then pg_catalog.left(spec, greatest(spec_runes, 0)) else '' end as part) s
$$;

-- An issue's text at text version version: main's text at 1, and embedding_issue_text_at at L at 2.
create function public.embedding_issue_text(version smallint, key text, title text, spec text) returns text
language sql immutable parallel safe as $$
  select case version
    when 1 then public.issue_embedding_text(title, spec)
    when 2 then public.embedding_issue_text_at(key, title, spec, public.embedding_issue_spec_runes())
  end
$$;

-- 20261109120000's embeddings_enqueue, which writes nothing once the embeddings store's set is
-- dropped: the issue triggers of every build call it.
create or replace function embeddings_enqueue(p_kind text, p_id text, p_text text) returns void
language plpgsql as $$
declare
  v_hash text := encode(sha256(convert_to(p_text, 'UTF8')), 'hex');
begin
  perform 1 from public.embedding_sets s where s.store = 'embeddings' and s.dropped_at is not null;
  if found then
    return;
  end if;
  insert into embeddings (kind, id, text_snapshot, content_hash, project_key)
  values (p_kind, p_id, p_text, v_hash, embeddings_owner_project_key(p_kind, p_id))
  on conflict (kind, id) do update
    set text_snapshot = excluded.text_snapshot,
        content_hash = excluded.content_hash,
        project_key = excluded.project_key,
        attempt_count = 0,
        confirmed_failures = 0,
        next_attempt_at = now(),
        dead = false,
        dead_model = null,
        pending_since = now()
    where embeddings.content_hash is distinct from excluded.content_hash;
  if found then
    perform pg_notify('dispatch_embeddings', '');
  end if;
end;
$$;

-- 20261109120000's embeddings_enqueue_window, which writes nothing once the embeddings store's set
-- is dropped: refs' window statement of every build calls it.
create or replace function embeddings_enqueue_window(p_kind text, p_id text, p_text text, p_covers text[]) returns void
language plpgsql as $$
declare
  v_hash text := encode(sha256(convert_to(p_text, 'UTF8')), 'hex');
begin
  perform 1 from public.embedding_sets s where s.store = 'embeddings' and s.dropped_at is not null;
  if found then
    return;
  end if;
  insert into embeddings (kind, id, text_snapshot, content_hash, covers, project_key)
  values (p_kind, p_id, p_text, v_hash, p_covers, embeddings_owner_project_key(p_kind, p_id))
  on conflict (kind, id) do update
    set text_snapshot = excluded.text_snapshot,
        content_hash = excluded.content_hash,
        covers = excluded.covers,
        project_key = excluded.project_key,
        attempt_count = 0,
        confirmed_failures = 0,
        next_attempt_at = now(),
        dead = false,
        dead_model = null,
        pending_since = now()
    where embeddings.content_hash is distinct from excluded.content_hash;
  if found then
    perform pg_notify('dispatch_embeddings', '');
  end if;
end;
$$;

-- One row of one set of the new store, written as embeddings_enqueue_window (20261109120000) writes
-- a row of embeddings, with the owner's project resolved by the caller.
create function public.embedding_set_enqueue(p_set_id integer, p_kind text, p_id text, p_text text, p_covers text[], p_project_key text) returns void
language plpgsql as $$
declare
  v_hash text := pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(p_text, 'UTF8')), 'hex');
begin
  insert into public.embedding_set_rows as r (set_id, kind, id, text_snapshot, content_hash, covers, project_key)
  values (p_set_id, p_kind, p_id, p_text, v_hash, p_covers, p_project_key)
  on conflict (set_id, kind, id) do update
    set text_snapshot = excluded.text_snapshot,
        content_hash = excluded.content_hash,
        covers = excluded.covers,
        project_key = excluded.project_key,
        attempt_count = 0,
        confirmed_failures = 0,
        next_attempt_at = pg_catalog.now(),
        dead = false,
        pending_since = pg_catalog.now()
    where r.content_hash is distinct from excluded.content_hash;
  if found then
    perform pg_catalog.pg_notify('dispatch_embeddings', '');
  end if;
end $$;

-- One window into the one set of the new store p_set_id names, with the owner's project resolved
-- as embeddings_enqueue_window resolves it.
create function public.embedding_set_enqueue_window(p_set_id integer, p_kind text, p_id text, p_text text, p_covers text[]) returns void
language plpgsql as $$
begin
  perform public.embedding_set_enqueue(p_set_id, p_kind, p_id, p_text, p_covers, public.embeddings_owner_project_key(p_kind, p_id));
end $$;

-- An issue's text into every live set of the new store, each at its own text version, in the order
-- of their ids, from the spec its caller read for the embeddings store's text: the markdown is
-- read and detoasted once a write, whichever trigger made it.
create function public.embedding_set_enqueue_issue(p_key text, p_title text, p_spec text) returns void
language plpgsql as $$
declare
  v_project text;
begin
  perform 1 from public.embedding_sets s where s.store = 'embedding_set_rows' and s.dropped_at is null;
  if not found then
    return;
  end if;
  v_project := public.embeddings_owner_project_key('issue', p_key);
  perform public.embedding_set_enqueue(s.id, 'issue', p_key, public.embedding_issue_text(s.text_version, p_key, p_title, p_spec), null, v_project)
  from public.embedding_sets s
  where s.store = 'embedding_set_rows' and s.dropped_at is null
  order by s.id;
end $$;

-- 0140's function, which then sends the issue to every live set of the new store, and marks the
-- owners whose context names a changed title (embedding_windows_owe_issue). 0073's trigger runs it
-- on an update of the title whether or not the title changed, so the marks wait for a change.
create or replace function embeddings_enqueue_issue() returns trigger language plpgsql as $$
declare
  v_spec text := issue_embedding_spec(new.key);
begin
  perform embeddings_enqueue('issue', new.key, issue_embedding_text(new.title, v_spec));
  perform public.embedding_set_enqueue_issue(new.key, new.title, v_spec);
  if tg_op = 'UPDATE' then
    if old.title is distinct from new.title then
      perform public.embedding_windows_owe_issue(new.key);
    end if;
  end if;
  return new;
end;
$$;

-- 20261128062654's function, which then sends the issue to every live set of the new store. It
-- keeps 20261128062654's probe: a statement that inserts many versions of the primary document
-- enqueues the issue, and sends it, at its highest version's firing alone, since every firing
-- reads the same latest version (issue_embedding_spec). That migration sorts before this one, so
-- this body replaces its body in every database, and without the probe this migration would undo it.
create or replace function embeddings_enqueue_issue_spec() returns trigger language plpgsql as $$
declare
  v_key text;
  v_title text;
  v_spec text;
begin
  select i.key, i.title into v_key, v_title
  from artifacts a join issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary;
  if found and not exists (
    select 1 from artifact_versions v
    where v.artifact_id = new.artifact_id and v.number > new.number
  ) then
    v_spec := issue_embedding_spec(v_key);
    perform embeddings_enqueue('issue', v_key, issue_embedding_text(v_title, v_spec));
    perform public.embedding_set_enqueue_issue(v_key, v_title, v_spec);
  end if;
  return new;
end;
$$;

-- The owners whose windows' context at text version 2 names issue p_key's title, each where the
-- window arm would take it: the issue's documents, comments, messages and asks the block index has
-- reached, by the predicates of refs.DocumentsOwedWindows and refs.ItemsOwedWindows.
create function public.embedding_window_owners_of_issue(p_key text) returns table (kind text, owner_key text)
language sql stable as $$
  select 'document_block', a.id::text
  from public.artifacts a join public.document_block_versions v on v.artifact_id = a.id
  where a.issue_key = p_key
    and (v.version is not null or exists (select 1 from public.document_blocks b where b.artifact_id = a.id))
  union all
  select 'comment_block', 'comment/' || c.id::text
  from public.comments c join public.comment_block_state s on s.comment_id = c.id
  where c.issue_key = p_key
    and (s.body_sha256 is not null or exists (select 1 from public.comment_blocks b where b.comment_id = c.id and b.position is not null))
  union all
  select 'message_block', 'message/' || m.id::text
  from public.messages m join public.message_block_state s on s.message_id = m.id
  where m.issue_key = p_key
    and (s.body_sha256 is not null or exists (select 1 from public.message_blocks b where b.message_id = m.id and b.position is not null))
  union all
  select 'ask_part', 'ask/' || k.id::text
  from public.asks k join public.ask_block_state s on s.ask_id = k.id
  where k.issue_key = p_key
    and (s.body_sha256 is not null or exists (select 1 from public.ask_blocks b where b.ask_id = k.id and b.position is not null))
$$;

-- The owners whose windows' context at text version 2 names document p_artifact_id's name, each
-- where the window arm would take it: the document itself, and the comments and asks written on it,
-- which stand on a project document (comments_one_owner, asks_one_owner).
create function public.embedding_window_owners_of_document(p_artifact_id uuid) returns table (kind text, owner_key text)
language sql stable as $$
  select 'document_block', v.artifact_id::text
  from public.document_block_versions v
  where v.artifact_id = p_artifact_id
    and (v.version is not null or exists (select 1 from public.document_blocks b where b.artifact_id = v.artifact_id))
  union all
  select 'comment_block', 'comment/' || c.id::text
  from public.comments c join public.comment_block_state s on s.comment_id = c.id
  where c.artifact_id = p_artifact_id
    and (s.body_sha256 is not null or exists (select 1 from public.comment_blocks b where b.comment_id = c.id and b.position is not null))
  union all
  select 'ask_part', 'ask/' || k.id::text
  from public.asks k join public.ask_block_state s on s.ask_id = k.id
  where k.artifact_id = p_artifact_id
    and (s.body_sha256 is not null or exists (select 1 from public.ask_blocks b where b.ask_id = k.id and b.position is not null))
$$;

-- A retitle's marks: each owner whose context names issue p_key's title, for every live set of the
-- new store at text version 2, inserted in the mark order (the header, embedding_windows_owed); a
-- mark already there takes a new generation. With no such set it is one probe of the catalog.
create function public.embedding_windows_owe_issue(p_key text) returns void
language plpgsql as $$
begin
  perform 1 from public.embedding_sets s
  where s.store = 'embedding_set_rows' and s.dropped_at is null and s.text_version = 2;
  if not found then
    return;
  end if;
  insert into public.embedding_windows_owed (set_id, kind, owner_key)
  select s.id, o.kind, o.owner_key
  from public.embedding_sets s cross join public.embedding_window_owners_of_issue(p_key) o
  where s.store = 'embedding_set_rows' and s.dropped_at is null and s.text_version = 2
  order by s.id, o.kind, o.owner_key
  on conflict (set_id, kind, owner_key) do update set generation = default;
end $$;

-- The marks of owners p_owner_keys, of window kind p_kind, for every live set of the new store,
-- inserted in the mark order (the header, embedding_windows_owed), each owner once; a mark already
-- there takes a new generation. The transaction of a statement that sets windows_owed_at on several
-- owners calls it before that statement (the header names them), so the marks the trigger on the
-- state tables then writes are rows the transaction holds already, taken in the mark order.
create function public.embedding_windows_owe_owners(p_kind text, p_owner_keys text[]) returns void
language plpgsql as $$
begin
  insert into public.embedding_windows_owed (set_id, kind, owner_key)
  select s.id, p_kind, o.owner_key
  from public.embedding_sets s
  cross join (select distinct u.owner_key from pg_catalog.unnest(p_owner_keys) as u (owner_key)) o
  where s.store = 'embedding_set_rows' and s.dropped_at is null
  order by s.id, o.owner_key
  on conflict (set_id, kind, owner_key) do update set generation = default;
end $$;

-- A statement's rows of embedding_set_rows: one delta row per class it moved, its old rows minus and
-- its new rows plus, so an update that leaves each row in its class writes none. Each branch reads
-- the transition tables its trigger names; plpgsql plans a statement only when it first runs it.
create function public.embedding_set_count_rows() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    insert into public.embedding_set_count_deltas (set_id, kind, matched, dead, items)
    select r.set_id, r.kind, coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false), r.dead, pg_catalog.count(*)
    from new_rows r
    where r.text_snapshot ~ '[^[:space:]]'
    group by 1, 2, 3, 4;
  elsif tg_op = 'UPDATE' then
    insert into public.embedding_set_count_deltas (set_id, kind, matched, dead, items)
    select w.set_id, w.kind, w.matched, w.dead, pg_catalog.sum(w.items)
    from (select r.set_id, r.kind, coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false) as matched, r.dead, -1 as items
          from old_rows r
          where r.text_snapshot ~ '[^[:space:]]'
          union all
          select r.set_id, r.kind, coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false), r.dead, 1
          from new_rows r
          where r.text_snapshot ~ '[^[:space:]]') w
    group by 1, 2, 3, 4
    having pg_catalog.sum(w.items) <> 0;
  else
    insert into public.embedding_set_count_deltas (set_id, kind, matched, dead, items)
    select r.set_id, r.kind, coalesce(r.embedding is not null and r.embedded_hash = r.content_hash, false), r.dead, -pg_catalog.count(*)
    from old_rows r
    where r.text_snapshot ~ '[^[:space:]]'
    group by 1, 2, 3, 4;
  end if;
  return null;
end $$;

-- A truncate of embedding_set_rows takes every set's rows: every base row goes to 0 and every delta
-- row goes.
create function public.embedding_set_rows_truncated() returns trigger
language plpgsql as $$
begin
  update public.embedding_set_counts set items = 0 where items <> 0;
  delete from public.embedding_set_count_deltas;
  return null;
end $$;

-- A write that sets an owner's windows_owed_at marks the owner, under its window kind (tg_argv[0]),
-- for every live set of the new store, inserted in the mark order (the header,
-- embedding_windows_owed): the kind and the owner are this row's, so it is the order of the sets'
-- ids. A mark already there takes a new generation.
create function public.embedding_windows_owe() returns trigger
language plpgsql as $$
declare
  v_owner text;
begin
  if tg_argv[0] = 'document_block' then
    v_owner := new.artifact_id::text;
  elsif tg_argv[0] = 'comment_block' then
    v_owner := 'comment/' || new.comment_id::text;
  elsif tg_argv[0] = 'message_block' then
    v_owner := 'message/' || new.message_id::text;
  elsif tg_argv[0] = 'ask_part' then
    v_owner := 'ask/' || new.ask_id::text;
  else
    raise exception 'embedding_windows_owe: unknown window kind %', tg_argv[0];
  end if;
  insert into public.embedding_windows_owed (set_id, kind, owner_key)
  select s.id, tg_argv[0], v_owner
  from public.embedding_sets s
  where s.store = 'embedding_set_rows' and s.dropped_at is null
  order by s.id
  on conflict (set_id, kind, owner_key) do update set generation = default;
  return null;
end $$;

-- The delete of an owner's state row, which goes only with the owner (on delete cascade), takes the
-- owner's marks, under its window kind (tg_argv[0]), of every set: no write can fill them. It locks
-- them in the mark order (the header, embedding_windows_owed) before the delete, which takes its
-- rows in no set order.
create function public.embedding_windows_forget() returns trigger
language plpgsql as $$
declare
  v_owner text;
begin
  if tg_argv[0] = 'document_block' then
    v_owner := old.artifact_id::text;
  elsif tg_argv[0] = 'comment_block' then
    v_owner := 'comment/' || old.comment_id::text;
  elsif tg_argv[0] = 'message_block' then
    v_owner := 'message/' || old.message_id::text;
  elsif tg_argv[0] = 'ask_part' then
    v_owner := 'ask/' || old.ask_id::text;
  else
    raise exception 'embedding_windows_forget: unknown window kind %', tg_argv[0];
  end if;
  perform 1 from public.embedding_windows_owed o
  where o.kind = tg_argv[0] and o.owner_key = v_owner
  order by o.set_id, o.kind, o.owner_key
  for update;
  delete from public.embedding_windows_owed o where o.kind = tg_argv[0] and o.owner_key = v_owner;
  return null;
end $$;

create trigger embedding_set_count_insert after insert on public.embedding_set_rows
  referencing new table as new_rows
  for each statement execute function public.embedding_set_count_rows();
create trigger embedding_set_count_update after update on public.embedding_set_rows
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.embedding_set_count_rows();
create trigger embedding_set_count_delete after delete on public.embedding_set_rows
  referencing old table as old_rows
  for each statement execute function public.embedding_set_count_rows();
create trigger embedding_set_count_truncate after truncate on public.embedding_set_rows
  for each statement execute function public.embedding_set_rows_truncated();

-- The triggers of the four state tables, in the order "What it locks" names, each table's two
-- together.
create trigger embedding_windows_owed_mark after insert or update of windows_owed_at on public.document_block_versions
  for each row when (new.windows_owed_at is not null) execute function public.embedding_windows_owe('document_block');
create trigger embedding_windows_owed_forget after delete on public.document_block_versions
  for each row execute function public.embedding_windows_forget('document_block');
create trigger embedding_windows_owed_mark after insert or update of windows_owed_at on public.comment_block_state
  for each row when (new.windows_owed_at is not null) execute function public.embedding_windows_owe('comment_block');
create trigger embedding_windows_owed_forget after delete on public.comment_block_state
  for each row execute function public.embedding_windows_forget('comment_block');
create trigger embedding_windows_owed_mark after insert or update of windows_owed_at on public.message_block_state
  for each row when (new.windows_owed_at is not null) execute function public.embedding_windows_owe('message_block');
create trigger embedding_windows_owed_forget after delete on public.message_block_state
  for each row execute function public.embedding_windows_forget('message_block');
create trigger embedding_windows_owed_mark after insert or update of windows_owed_at on public.ask_block_state
  for each row when (new.windows_owed_at is not null) execute function public.embedding_windows_owe('ask_part');
create trigger embedding_windows_owed_forget after delete on public.ask_block_state
  for each row execute function public.embedding_windows_forget('ask_part');

-- squawk-ignore prefer-bigint-over-int
alter table public.server_processes add column vector_set_ids integer[];
