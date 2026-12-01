-- 20261130180342_backlink_counts.up.sql — the tables of the issue's backlink count kept in the
-- background, and the triggers that mark, in the same transaction, every write of what it counts.
--
-- Why it exists. The issue read counts what references the issue with refs.backlinkCountSQL
-- inside the read, and on the largest issues of production that one statement takes hundreds of
-- milliseconds warm and seconds cold, far past what the read may take. The count changes far less
-- often than it is read, so it is kept in the background: each write leaves a mark naming what it
-- changed, and a worker counts each named issue again after the write has committed, with the
-- same statement, and stores the count. This migration makes the tables the worker and the read
-- keep that in, and the marks. No code reads or writes the tables yet but the triggers.
--
-- The tables:
--
--   - backlink_count_definitions, one row per definition: the identity of what the stored counts
--     count (the build's statement, its constants and what it reads, and the catalog's
--     fingerprint of that, backlink_count_fingerprint_of below), with when it was registered,
--     last seen, filled and swept.
--   - backlink_marks, the raw marks: one row per write statement that changed what the count
--     reads, with the relation, the operation, the issues the changed rows name (issues, sorted
--     and distinct) and the other nodes they name (nodes, a jsonb array of [kind, id] pairs, so a
--     pair stays a pair, sorted and distinct). Only the triggers and the two functions below
--     write it.
--   - backlink_mark_takes, one row per raw mark a definition took: its worker has turned the mark
--     into issue marks of its own. Its index on mark_id serves the delete of a raw mark, which
--     cascades to the mark's takes, since the primary key leads with the definition.
--   - backlink_issue_marks, one definition's debt for one issue, one row per (issue, raw mark),
--     made when it takes the raw mark; at is the raw mark's.
--   - backlink_count_claims, one row per issue, shared by every definition: the row a worker
--     locks while it counts the issue, so two workers, of one definition or of two, never count
--     one issue at once.
--   - issue_backlink_counts, the stored counts: one row per issue, definition and part, only for
--     a completed count. Part '' is the count for a reader who is the author of no node; any
--     other part is an author's canonical identity, and holds what that author's own nodes add.
--   - backlink_count_reports, one row for each report of a definition's queue by a process.
--
-- A mark holds no foreign key to a claim, an issue mark or a count, and the triggers update no
-- row: a write appends its mark and waits on nothing a worker holds, and two writes into one
-- issue do not wait for each other at a mark. The claims and the counts hold no foreign key to
-- issues either, since the count of an issue a write removed is deleted by the worker that counts
-- it.
--
-- The raw marks' autovacuum settings are search_coverage_deltas' (20261124011834): the workers
-- delete each mark once every definition took it, so the table's dead rows grow while its live
-- rows stay near zero, and with autovacuum_vacuum_scale_factor = 0 it is vacuumed after every
-- 10,000 dead rows, whatever its size.
--
-- The marks. The count reads 14 relations through its nine arms and the three SQL functions it
-- calls (block_ref_listed, block_pointer_targets, user_threads_login, which reads none), and no
-- view; none of them is partitioned. Each carries four triggers, named
-- backlink_mark_<relation>_<event>:
--
--   - after insert, after update and after delete, for each statement, with the statement's
--     transition rows (new_rows, old_rows); Postgres takes transition tables only on a trigger of
--     one event and with no column list, so these are three triggers running one function,
--     backlink_mark_<relation>(). It reads the transition rows alone and inserts at most one raw
--     mark: the issues the changed rows name themselves, and the nodes they name that are no
--     issue (the source of a link, a node, a block and its join key), from the old rows and the
--     new ones; none when they name nothing. An update marks only the rows whose columns the
--     count reads changed, both ways and counted as a multiset, so an update of an issue's title
--     or of a node's made_at leaves no mark. It notifies dispatch_backlink_marks only when it
--     inserted a mark. A cascaded delete fires the child's own delete trigger with the rows it
--     deleted, as 20261117025907 relies on too. COPY fires the insert trigger, and an upsert
--     both the insert and the update one.
--   - before truncate, for each statement, with no transition table: backlink_mark_truncate()
--     inserts one raw mark naming every issue, read before a truncate of issues itself empties
--     it, so the worker counts every issue again with no sweep.
--
-- What each relation's rows name is refs.backlinkMarkedRelations, the Go table each
-- backlink_mark_<relation>() is written from (refs.backlinkMarkFunction), and the worker turns a
-- node into its issues in its own snapshot, after the write committed: a lookup inside the
-- writer's transaction could miss a link another transaction adds at the same moment.
-- refs' TestTriggerInventoryFromIssueStatement reads the relations, columns and functions the
-- statement reads from Postgres itself (pg_depend) and holds every relation, and each of its
-- partitions, to its four triggers and its function to that text, and
-- TestEveryCountedWriteLeavesItsMark holds each mark to what its write changed.
--
-- The two functions that write a raw mark outside a trigger, relation '' and op the reason they
-- are given: backlink_mark_issues(keys, reason) names the keys it is given, for the sweep and the
-- repairs; backlink_mark_every_issue(reason) names every key of issues and every issue_key with a
-- stored count, so a key a bulk load removed from issues is counted too and loses its count, for
-- a restore or a bulk load with the triggers off. backlink_mark_issues(text[], text) shares its
-- name with the trigger function of issues, backlink_mark_issues(), which takes no argument: the
-- trigger functions are named by their relation, and Postgres tells the two apart by their
-- arguments.
--
-- backlink_count_fingerprint_of(relations, views, functions) is the catalog's part of a
-- definition: the md5 of, in name order, each listed relation's kind and its listed columns
-- (name, type, not null), each listed view's kind, columns and pg_get_viewdef, each listed
-- function's pg_get_functiondef, each backlink_mark_* trigger's pg_get_triggerdef and its
-- function's pg_get_functiondef, and its own definition. A relation is listed as
-- `relation:column,column,...`, a view by its name and a function as `name(argument types)`, each
-- in public; an object that does not exist is hashed as missing. It reads every object by name and
-- hashes no oid, so two databases with one schema answer one value, and a migration that changes
-- nothing a build's statement reads (a new table, a column the statement does not read) leaves
-- that build's fingerprint as it was. refs' backlinkCountRelations, backlinkCountViews and
-- backlinkCountFunctions are the lists the build's own statement reads.
--
-- The triggers are ordinary triggers. The census admits no ENABLE ALWAYS TRIGGER (pgmigrate's
-- catalogOnlyAlterTable), so a write under session_replication_role = replica (a restore, a
-- logical-replication apply) or with `alter table … disable trigger user` fires none of them, and
-- such a write ends by calling backlink_mark_every_issue. Logical replication into these
-- relations is not supported: its apply fires row triggers and not statement triggers.
--
-- Every name is written with its schema and every function the bodies call with pg_catalog, as
-- 20261124011834 writes its own: these functions run under the caller's search_path.
--
-- What it locks. Each create trigger takes SHARE ROW EXCLUSIVE on its table and holds it to the
-- commit: a read of the table waits for nothing, and a write of it waits for the migration to
-- commit. The migration reads no row, so it holds those locks for as long as its catalog writes
-- take. The tables and the functions come first, since neither locks a table the server writes,
-- and the triggers after them, table by table in one fixed order, the store's lock order
-- (api/inbox_read.go's markInboxReadThreads, which store/storetest/lockstep/sites.go holds every
-- writer of the store to): graph_nodes first, since every writer writes a node before the row
-- that names it; then the rows that project it, in the order one write reaches them, issues,
-- issue_links, artifacts, document_blocks, block_refs, then each item's blocks before its block
-- refs (comment_blocks, comment_block_refs, message_blocks, message_block_refs, ask_blocks,
-- ask_block_refs), then refs, which a re-index replaces after the blocks (refs.replaceRefs after
-- refs.IndexBlocks); and graph_tuples last, since a tuple is appended after the event that causes
-- it. The migration still holds each table's lock while it waits for the next, so a writer that
-- takes two of these tables in another order closes a cycle with it. The lock_timeout below,
-- 500 ms, is shorter than deadlock_timeout (1 s by default), so against any such writer the
-- migration gives up first, before either deadlock check runs: it fails with 55P03 having applied
-- nothing, the writer finishes, and pgmigrate applies it again, up to pgmigrate.LockTimeoutAttempts
-- times in the same boot, then at the next boot. It carries 20261124011834's cost too: Postgres
-- cancels an autovacuum that holds a lock only after the waiter has waited deadlock_timeout, so an
-- autovacuum of one of the 14 tables outlasts the migration's wait, and the census refuses the
-- migration while one holds a lock on them (internal/pgmigrate/census.go, cancelsAutovacuum). The
-- seven new tables no other session can reach before the commit.
--
-- Why the census admits it. Each statement is a catalog-only kind (pgmigrate's
-- catalogOnlyStatements): a set of lock_timeout, which bounds the migration's own wait and keeps
-- the exemption the rest earn; create table, with no INHERITS or PARTITION OF, the storage
-- parameters of the raw marks included, since a new table holds no row, and with foreign keys
-- only to the tables it creates; create index, on a table it creates, which has no row to read;
-- create function in plpgsql or sql; and create trigger, which runs only on later writes, never
-- on the rows already there. So it applies whatever the size of graph_tuples, graph_nodes and the
-- other twelve tables, and the census answers 0. A later bounded write of graph_tuples or
-- graph_nodes, which the census admits above its size limit only beside triggers a person has
-- reviewed, is admitted beside these: pgmigrate's reviewedTriggers holds each of their four, and
-- the store's TestTheReviewedTriggersAreTheOnesTheStoreHolds holds them to the text reviewed.
--
-- During a roll and after one. The release before this one neither reads nor writes the new
-- tables, and the triggers are the database's, so its writes are marked as well, and the next
-- worker counts them. Rolled back past this release, the triggers stay and keep inserting raw
-- marks that no worker takes, one for each write statement that changes what the count reads,
-- until a release with the worker runs again.
set local lock_timeout = '500ms';

create table public.backlink_count_definitions (
  id text primary key,
  build_hash text not null,
  catalog_fingerprint text not null,
  inputs jsonb not null,
  registered_at timestamptz not null,
  seen_at timestamptz not null,
  fill_started_at timestamptz,
  fill_ended_at timestamptz,
  first_sweep_started_at timestamptz,
  first_sweep_ended_at timestamptz,
  last_sweep_started_at timestamptz,
  last_sweep_ended_at timestamptz
);

create table public.backlink_marks (
  id bigint generated always as identity primary key,
  at timestamptz not null default pg_catalog.clock_timestamp(),
  relation text not null,
  op text not null,
  issues text[] not null,
  nodes jsonb not null
) with (autovacuum_vacuum_scale_factor = 0, autovacuum_vacuum_threshold = 10000);

create table public.backlink_mark_takes (
  definition_id text not null references public.backlink_count_definitions (id) on delete cascade,
  mark_id bigint not null references public.backlink_marks (id) on delete cascade,
  primary key (definition_id, mark_id)
);

create index backlink_mark_takes_mark_id on public.backlink_mark_takes (mark_id);

create table public.backlink_issue_marks (
  definition_id text not null,
  issue_key text not null,
  mark_id bigint not null,
  at timestamptz not null,
  primary key (definition_id, issue_key, mark_id)
);

create table public.backlink_count_claims (
  issue_key text primary key
);

create table public.issue_backlink_counts (
  issue_key text not null,
  definition_id text not null,
  part text not null,
  count int not null,
  counted_at timestamptz not null,
  first_counted_at timestamptz not null,
  generation bigint not null,
  primary key (issue_key, definition_id, part)
);

create table public.backlink_count_reports (
  definition_id text not null references public.backlink_count_definitions (id) on delete cascade,
  process text not null,
  reported_at timestamptz not null,
  worker_age_ms bigint not null,
  query_age_ms bigint not null,
  issue_marks bigint not null,
  marks_untaken bigint not null,
  primary key (definition_id, process, reported_at)
);

-- Each relation's mark, as refs.backlinkMarkFunction writes it from refs.backlinkMarkedRelations.
-- Each branch reads the transition tables its trigger names; plpgsql plans a statement only when
-- it first runs it, so a branch another trigger takes is never planned against tables it lacks.
-- An update's marked rows are the old and the new rows of each value of the counted columns whose
-- number of rows the update changed, found by one sort of the two sides partitioned by those
-- columns: null-safe, and with no join of the two sides, whose `is not distinct from` could not be
-- hashed.
create function public.backlink_mark_artifacts() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from new_rows r
      cross join lateral (values
        (r.issue_key, null, null),
        (null, 'artifact', r.ref_key),
        (null, 'artifact-id', r.id::text)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'insert', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from (select s.id, s.issue_key, s.ref_key
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.id, w.issue_key, w.ref_key) as moved
              from (select 1 as side, o.id, o.issue_key, o.ref_key from old_rows o
                    union all select -1 as side, n.id, n.issue_key, n.ref_key from new_rows n) w) s
        where s.moved <> 0) r
      cross join lateral (values
        (r.issue_key, null, null),
        (null, 'artifact', r.ref_key),
        (null, 'artifact-id', r.id::text)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'update', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from old_rows r
      cross join lateral (values
        (r.issue_key, null, null),
        (null, 'artifact', r.ref_key),
        (null, 'artifact-id', r.id::text)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'delete', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.backlink_mark_ask_block_refs() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from new_rows r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, 'ask_block', case when r.to_kind <> 'issue' then r.from_node end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'insert', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from (select s.ask_id, s.block_id, s.from_node, s.to_id, s.to_kind
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.ask_id, w.block_id, w.from_node, w.to_id, w.to_kind) as moved
              from (select 1 as side, o.ask_id, o.block_id, o.from_node, o.to_id, o.to_kind from old_rows o
                    union all select -1 as side, n.ask_id, n.block_id, n.from_node, n.to_id, n.to_kind from new_rows n) w) s
        where s.moved <> 0) r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, 'ask_block', case when r.to_kind <> 'issue' then r.from_node end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'update', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from old_rows r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, 'ask_block', case when r.to_kind <> 'issue' then r.from_node end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'delete', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.backlink_mark_ask_blocks() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from new_rows r
      cross join lateral (values
        (null, 'ask_block', r.node_id),
        (null, 'ask_block_key', r.ask_id::text || '/' || r.block_id)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'insert', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from (select s.ask_id, s.block_id, s.position, s.node_id
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.ask_id, w.block_id, w.position) as moved
              from (select 1 as side, o.ask_id, o.block_id, o.position, o.node_id from old_rows o
                    union all select -1 as side, n.ask_id, n.block_id, n.position, n.node_id from new_rows n) w) s
        where s.moved <> 0) r
      cross join lateral (values
        (null, 'ask_block', r.node_id),
        (null, 'ask_block_key', r.ask_id::text || '/' || r.block_id)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'update', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from old_rows r
      cross join lateral (values
        (null, 'ask_block', r.node_id),
        (null, 'ask_block_key', r.ask_id::text || '/' || r.block_id)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'delete', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.backlink_mark_block_refs() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from new_rows r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, 'block', case when r.to_kind <> 'issue' then r.from_node end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'insert', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from (select s.artifact_id, s.from_node, s.kind, s.node_address, s.node_kind, s.to_id, s.to_kind, s.to_types
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.artifact_id, w.from_node, w.kind, w.node_address, w.node_kind, w.to_id, w.to_kind, w.to_types) as moved
              from (select 1 as side, o.artifact_id, o.from_node, o.kind, o.node_address, o.node_kind, o.to_id, o.to_kind, o.to_types from old_rows o
                    union all select -1 as side, n.artifact_id, n.from_node, n.kind, n.node_address, n.node_kind, n.to_id, n.to_kind, n.to_types from new_rows n) w) s
        where s.moved <> 0) r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, 'block', case when r.to_kind <> 'issue' then r.from_node end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'update', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from old_rows r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, 'block', case when r.to_kind <> 'issue' then r.from_node end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'delete', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.backlink_mark_comment_block_refs() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from new_rows r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, 'comment_block', case when r.to_kind <> 'issue' then r.from_node end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'insert', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from (select s.block_id, s.comment_id, s.from_node, s.to_id, s.to_kind
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.block_id, w.comment_id, w.from_node, w.to_id, w.to_kind) as moved
              from (select 1 as side, o.block_id, o.comment_id, o.from_node, o.to_id, o.to_kind from old_rows o
                    union all select -1 as side, n.block_id, n.comment_id, n.from_node, n.to_id, n.to_kind from new_rows n) w) s
        where s.moved <> 0) r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, 'comment_block', case when r.to_kind <> 'issue' then r.from_node end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'update', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from old_rows r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, 'comment_block', case when r.to_kind <> 'issue' then r.from_node end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'delete', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.backlink_mark_comment_blocks() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from new_rows r
      cross join lateral (values
        (null, 'comment_block', r.node_id),
        (null, 'comment_block_key', r.comment_id::text || '/' || r.block_id)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'insert', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from (select s.block_id, s.comment_id, s.position, s.node_id
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.block_id, w.comment_id, w.position) as moved
              from (select 1 as side, o.block_id, o.comment_id, o.position, o.node_id from old_rows o
                    union all select -1 as side, n.block_id, n.comment_id, n.position, n.node_id from new_rows n) w) s
        where s.moved <> 0) r
      cross join lateral (values
        (null, 'comment_block', r.node_id),
        (null, 'comment_block_key', r.comment_id::text || '/' || r.block_id)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'update', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from old_rows r
      cross join lateral (values
        (null, 'comment_block', r.node_id),
        (null, 'comment_block_key', r.comment_id::text || '/' || r.block_id)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'delete', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.backlink_mark_document_blocks() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from new_rows r
      cross join lateral (values
        (null, 'block', r.node_id)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'insert', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from (select s.node_id, s.type
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.node_id, w.type) as moved
              from (select 1 as side, o.node_id, o.type from old_rows o
                    union all select -1 as side, n.node_id, n.type from new_rows n) w) s
        where s.moved <> 0) r
      cross join lateral (values
        (null, 'block', r.node_id)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'update', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from old_rows r
      cross join lateral (values
        (null, 'block', r.node_id)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'delete', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.backlink_mark_graph_nodes() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from new_rows r
      cross join lateral (values
        (case when r.kind = 'issue' then r.id end, null, null),
        (null, r.kind, r.id)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'insert', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from (select s.attributes, s.id, s.kind, s.made_by, s.state, s.visibility
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.attributes, w.id, w.kind, w.made_by, w.state, w.visibility) as moved
              from (select 1 as side, o.attributes, o.id, o.kind, o.made_by, o.state, o.visibility from old_rows o
                    union all select -1 as side, n.attributes, n.id, n.kind, n.made_by, n.state, n.visibility from new_rows n) w) s
        where s.moved <> 0) r
      cross join lateral (values
        (case when r.kind = 'issue' then r.id end, null, null),
        (null, r.kind, r.id)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'update', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from old_rows r
      cross join lateral (values
        (case when r.kind = 'issue' then r.id end, null, null),
        (null, r.kind, r.id)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'delete', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.backlink_mark_graph_tuples() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from new_rows r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'insert', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from (select s.asserted, s.from_id, s.from_kind, s.kind, s.seq, s.to_id, s.to_kind
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.asserted, w.from_id, w.from_kind, w.kind, w.seq, w.to_id, w.to_kind) as moved
              from (select 1 as side, o.asserted, o.from_id, o.from_kind, o.kind, o.seq, o.to_id, o.to_kind from old_rows o
                    union all select -1 as side, n.asserted, n.from_id, n.from_kind, n.kind, n.seq, n.to_id, n.to_kind from new_rows n) w) s
        where s.moved <> 0) r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'update', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from old_rows r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'delete', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.backlink_mark_issue_links() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from new_rows r
      cross join lateral (values
        (case when r.kind = 'blocked_by' then r.target_key end, null, null),
        (null, 'issue', r.issue_key)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'insert', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from (select s.issue_key, s.kind, s.target_key
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.issue_key, w.kind, w.target_key) as moved
              from (select 1 as side, o.issue_key, o.kind, o.target_key from old_rows o
                    union all select -1 as side, n.issue_key, n.kind, n.target_key from new_rows n) w) s
        where s.moved <> 0) r
      cross join lateral (values
        (case when r.kind = 'blocked_by' then r.target_key end, null, null),
        (null, 'issue', r.issue_key)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'update', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from old_rows r
      cross join lateral (values
        (case when r.kind = 'blocked_by' then r.target_key end, null, null),
        (null, 'issue', r.issue_key)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'delete', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.backlink_mark_issues() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from new_rows r
      cross join lateral (values
        (r.key, null, null),
        (r.parent_key, null, null),
        (null, 'issue', r.key)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'insert', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from (select s.key, s.parent_key
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.key, w.parent_key) as moved
              from (select 1 as side, o.key, o.parent_key from old_rows o
                    union all select -1 as side, n.key, n.parent_key from new_rows n) w) s
        where s.moved <> 0) r
      cross join lateral (values
        (r.key, null, null),
        (r.parent_key, null, null),
        (null, 'issue', r.key)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'update', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from old_rows r
      cross join lateral (values
        (r.key, null, null),
        (r.parent_key, null, null),
        (null, 'issue', r.key)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'delete', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.backlink_mark_message_block_refs() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from new_rows r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, 'message_block', case when r.to_kind <> 'issue' then r.from_node end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'insert', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from (select s.block_id, s.from_node, s.message_id, s.to_id, s.to_kind
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.block_id, w.from_node, w.message_id, w.to_id, w.to_kind) as moved
              from (select 1 as side, o.block_id, o.from_node, o.message_id, o.to_id, o.to_kind from old_rows o
                    union all select -1 as side, n.block_id, n.from_node, n.message_id, n.to_id, n.to_kind from new_rows n) w) s
        where s.moved <> 0) r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, 'message_block', case when r.to_kind <> 'issue' then r.from_node end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'update', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from old_rows r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, 'message_block', case when r.to_kind <> 'issue' then r.from_node end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'delete', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.backlink_mark_message_blocks() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from new_rows r
      cross join lateral (values
        (null, 'message_block', r.node_id),
        (null, 'message_block_key', r.message_id::text || '/' || r.block_id)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'insert', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from (select s.block_id, s.message_id, s.position, s.node_id
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.block_id, w.message_id, w.position) as moved
              from (select 1 as side, o.block_id, o.message_id, o.position, o.node_id from old_rows o
                    union all select -1 as side, n.block_id, n.message_id, n.position, n.node_id from new_rows n) w) s
        where s.moved <> 0) r
      cross join lateral (values
        (null, 'message_block', r.node_id),
        (null, 'message_block_key', r.message_id::text || '/' || r.block_id)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'update', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from old_rows r
      cross join lateral (values
        (null, 'message_block', r.node_id),
        (null, 'message_block_key', r.message_id::text || '/' || r.block_id)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'delete', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.backlink_mark_refs() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from new_rows r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'insert', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from (select s.from_id, s.from_kind, s.kind, s.to_id, s.to_kind
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.from_id, w.from_kind, w.kind, w.to_id, w.to_kind) as moved
              from (select 1 as side, o.from_id, o.from_kind, o.kind, o.to_id, o.to_kind from old_rows o
                    union all select -1 as side, n.from_id, n.from_kind, n.kind, n.to_id, n.to_kind from new_rows n) w) s
        where s.moved <> 0) r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'update', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    with named (issue, node_kind, node_id) as (
      select n.issue, n.node_kind, n.node_id
      from old_rows r
      cross join lateral (values
        (case when r.to_kind = 'issue' then r.to_id end, null, null),
        (null, r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (issue, node_kind, node_id))
    insert into public.backlink_marks (relation, op, issues, nodes)
    select tg_table_name, 'delete', m.issues, m.nodes
    from (select array(select distinct issue collate "C" from named where issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct node_kind collate "C" as kind, node_id collate "C" as id
                        from named where node_id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
  return null;
end $$;

-- A truncate of a marked relation, before it empties the relation: one mark naming every issue,
-- read before a truncate of issues itself empties it (refs.backlinkMarkTruncateSource). Postgres
-- runs every before truncate trigger of a statement, a cascade's included, before it empties any
-- table.
create function public.backlink_mark_truncate() returns trigger
language plpgsql as $$
begin
  insert into public.backlink_marks (relation, op, issues, nodes)
  values (tg_table_name, 'truncate', array(select i.key collate "C" from public.issues i order by 1), '[]');
  perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  return null;
end $$;

-- A mark of the issues keys names, relation '' and op reason, none where it names none: the sweep
-- marks each issue whose stored count it finds to differ, and the repairs the issues they owe.
create function public.backlink_mark_issues(keys text[], reason text) returns void
language plpgsql as $$
begin
  insert into public.backlink_marks (relation, op, issues, nodes)
  select '', reason, m.issues, '[]'
  from (select array(select distinct k collate "C" from pg_catalog.unnest(keys) k where k is not null order by 1) as issues) m
  where pg_catalog.cardinality(m.issues) > 0;
  if found then
    perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
  end if;
end $$;

-- A mark of every issue, relation '' and op reason: every key of issues, and every issue_key with
-- a stored count, so a key a bulk load removed from issues is marked too and its count pass
-- deletes its counts. A restore, or a bulk load with the triggers off, ends by calling it
-- (refs.MarkEveryIssue, `envoy-dispatch mark-backlink-counts`, scripts/restore-dispatch-dump.sh).
-- A later migration that replaces or rewrites a counted relation rather than writing it row by
-- row calls it twice in its own transaction: once before its first change, while the old
-- relations hold every key they can name, and once as its last statement. No worker takes either
-- mark before the migration commits, so together they name every key the old or the new relation
-- can name, a key the migration removed that was never counted among them: a count of it that a
-- worker made in a snapshot before the commit and stored after it is counted again, and deleted.
-- The store's TestEveryMigrationThatRewritesACountedRelationMarksEveryIssue holds every such
-- migration to both calls.
create function public.backlink_mark_every_issue(reason text) returns void
language plpgsql as $$
begin
  insert into public.backlink_marks (relation, op, issues, nodes)
  values ('', reason, array(select k.key collate "C"
                            from (select i.key from public.issues i
                                  union select c.issue_key from public.issue_backlink_counts c) k
                            order by 1), '[]');
  perform pg_catalog.pg_notify('dispatch_backlink_marks', '');
end $$;

-- The catalog's part of a definition, over the build's own lists ("The marks" above says what it
-- hashes and in what form each list names its objects). Each part is one line per object, sorted
-- by name in byte order, so no collation of the database orders it otherwise.
create function public.backlink_count_fingerprint_of(relations text[], views text[], functions text[]) returns text
language sql stable as $$
  with relation (name, columns) as (
    select pg_catalog.split_part(entry, ':', 1), pg_catalog.string_to_array(pg_catalog.split_part(entry, ':', 2), ',')
    from pg_catalog.unnest(relations) entry
  ), relation_line (name, line) as (
    select r.name, 'relation ' || r.name || ' ' || coalesce(c.relkind::text, 'missing') || coalesce((
      select pg_catalog.string_agg(' ' || col || ' ' || coalesce(pg_catalog.format_type(a.atttypid, a.atttypmod)
               || case when a.attnotnull then ' not null' else '' end, 'missing'), '' order by col collate "C")
      from pg_catalog.unnest(r.columns) col
      left join pg_catalog.pg_attribute a on a.attrelid = c.oid and a.attname = col and a.attnum > 0 and not a.attisdropped), '')
    from relation r
    left join pg_catalog.pg_class c on c.oid = pg_catalog.to_regclass('public.' || pg_catalog.quote_ident(r.name))
  ), view_line (name, line) as (
    select v.name, 'view ' || v.name || ' ' || coalesce(c.relkind::text || coalesce((
      select pg_catalog.string_agg(' ' || a.attname || ' ' || pg_catalog.format_type(a.atttypid, a.atttypmod)
               || case when a.attnotnull then ' not null' else '' end, '' order by a.attnum)
      from pg_catalog.pg_attribute a where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped), '')
      || ' ' || coalesce(pg_catalog.pg_get_viewdef(c.oid), ''), 'missing')
    from pg_catalog.unnest(views) v (name)
    left join pg_catalog.pg_class c on c.oid = pg_catalog.to_regclass('public.' || pg_catalog.quote_ident(v.name))
  ), function_line (name, line) as (
    select f.name, 'function ' || f.name || ' '
      || coalesce(pg_catalog.pg_get_functiondef(pg_catalog.to_regprocedure('public.' || f.name)), 'missing')
    from pg_catalog.unnest(functions) f (name)
  ), trigger_line (name, line) as (
    select c.relname || ' ' || t.tgname, 'trigger ' || pg_catalog.pg_get_triggerdef(t.oid) || ' '
      || pg_catalog.pg_get_functiondef(t.tgfoid)
    from pg_catalog.pg_trigger t
    join pg_catalog.pg_class c on c.oid = t.tgrelid
    join pg_catalog.pg_namespace s on s.oid = c.relnamespace
    where s.nspname = 'public' and not t.tgisinternal and t.tgname like 'backlink\_mark\_%'
  )
  select pg_catalog.md5(pg_catalog.concat_ws(E'\n',
    (select pg_catalog.string_agg(line, E'\n' order by name collate "C") from relation_line),
    (select pg_catalog.string_agg(line, E'\n' order by name collate "C") from view_line),
    (select pg_catalog.string_agg(line, E'\n' order by name collate "C") from function_line),
    (select pg_catalog.string_agg(line, E'\n' order by name collate "C") from trigger_line),
    'self ' || pg_catalog.pg_get_functiondef(
      pg_catalog.to_regprocedure('public.backlink_count_fingerprint_of(text[], text[], text[])'))))
$$;

-- The triggers, table by table in the order "What it locks" names (refs.backlinkMarkTriggers).
create trigger backlink_mark_graph_nodes_insert after insert on public.graph_nodes
  referencing new table as new_rows
  for each statement execute function public.backlink_mark_graph_nodes();
create trigger backlink_mark_graph_nodes_update after update on public.graph_nodes
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.backlink_mark_graph_nodes();
create trigger backlink_mark_graph_nodes_delete after delete on public.graph_nodes
  referencing old table as old_rows
  for each statement execute function public.backlink_mark_graph_nodes();
create trigger backlink_mark_graph_nodes_truncate before truncate on public.graph_nodes
  for each statement execute function public.backlink_mark_truncate();

create trigger backlink_mark_issues_insert after insert on public.issues
  referencing new table as new_rows
  for each statement execute function public.backlink_mark_issues();
create trigger backlink_mark_issues_update after update on public.issues
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.backlink_mark_issues();
create trigger backlink_mark_issues_delete after delete on public.issues
  referencing old table as old_rows
  for each statement execute function public.backlink_mark_issues();
create trigger backlink_mark_issues_truncate before truncate on public.issues
  for each statement execute function public.backlink_mark_truncate();

create trigger backlink_mark_issue_links_insert after insert on public.issue_links
  referencing new table as new_rows
  for each statement execute function public.backlink_mark_issue_links();
create trigger backlink_mark_issue_links_update after update on public.issue_links
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.backlink_mark_issue_links();
create trigger backlink_mark_issue_links_delete after delete on public.issue_links
  referencing old table as old_rows
  for each statement execute function public.backlink_mark_issue_links();
create trigger backlink_mark_issue_links_truncate before truncate on public.issue_links
  for each statement execute function public.backlink_mark_truncate();

create trigger backlink_mark_artifacts_insert after insert on public.artifacts
  referencing new table as new_rows
  for each statement execute function public.backlink_mark_artifacts();
create trigger backlink_mark_artifacts_update after update on public.artifacts
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.backlink_mark_artifacts();
create trigger backlink_mark_artifacts_delete after delete on public.artifacts
  referencing old table as old_rows
  for each statement execute function public.backlink_mark_artifacts();
create trigger backlink_mark_artifacts_truncate before truncate on public.artifacts
  for each statement execute function public.backlink_mark_truncate();

create trigger backlink_mark_document_blocks_insert after insert on public.document_blocks
  referencing new table as new_rows
  for each statement execute function public.backlink_mark_document_blocks();
create trigger backlink_mark_document_blocks_update after update on public.document_blocks
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.backlink_mark_document_blocks();
create trigger backlink_mark_document_blocks_delete after delete on public.document_blocks
  referencing old table as old_rows
  for each statement execute function public.backlink_mark_document_blocks();
create trigger backlink_mark_document_blocks_truncate before truncate on public.document_blocks
  for each statement execute function public.backlink_mark_truncate();

create trigger backlink_mark_block_refs_insert after insert on public.block_refs
  referencing new table as new_rows
  for each statement execute function public.backlink_mark_block_refs();
create trigger backlink_mark_block_refs_update after update on public.block_refs
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.backlink_mark_block_refs();
create trigger backlink_mark_block_refs_delete after delete on public.block_refs
  referencing old table as old_rows
  for each statement execute function public.backlink_mark_block_refs();
create trigger backlink_mark_block_refs_truncate before truncate on public.block_refs
  for each statement execute function public.backlink_mark_truncate();

create trigger backlink_mark_comment_blocks_insert after insert on public.comment_blocks
  referencing new table as new_rows
  for each statement execute function public.backlink_mark_comment_blocks();
create trigger backlink_mark_comment_blocks_update after update on public.comment_blocks
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.backlink_mark_comment_blocks();
create trigger backlink_mark_comment_blocks_delete after delete on public.comment_blocks
  referencing old table as old_rows
  for each statement execute function public.backlink_mark_comment_blocks();
create trigger backlink_mark_comment_blocks_truncate before truncate on public.comment_blocks
  for each statement execute function public.backlink_mark_truncate();

create trigger backlink_mark_comment_block_refs_insert after insert on public.comment_block_refs
  referencing new table as new_rows
  for each statement execute function public.backlink_mark_comment_block_refs();
create trigger backlink_mark_comment_block_refs_update after update on public.comment_block_refs
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.backlink_mark_comment_block_refs();
create trigger backlink_mark_comment_block_refs_delete after delete on public.comment_block_refs
  referencing old table as old_rows
  for each statement execute function public.backlink_mark_comment_block_refs();
create trigger backlink_mark_comment_block_refs_truncate before truncate on public.comment_block_refs
  for each statement execute function public.backlink_mark_truncate();

create trigger backlink_mark_message_blocks_insert after insert on public.message_blocks
  referencing new table as new_rows
  for each statement execute function public.backlink_mark_message_blocks();
create trigger backlink_mark_message_blocks_update after update on public.message_blocks
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.backlink_mark_message_blocks();
create trigger backlink_mark_message_blocks_delete after delete on public.message_blocks
  referencing old table as old_rows
  for each statement execute function public.backlink_mark_message_blocks();
create trigger backlink_mark_message_blocks_truncate before truncate on public.message_blocks
  for each statement execute function public.backlink_mark_truncate();

create trigger backlink_mark_message_block_refs_insert after insert on public.message_block_refs
  referencing new table as new_rows
  for each statement execute function public.backlink_mark_message_block_refs();
create trigger backlink_mark_message_block_refs_update after update on public.message_block_refs
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.backlink_mark_message_block_refs();
create trigger backlink_mark_message_block_refs_delete after delete on public.message_block_refs
  referencing old table as old_rows
  for each statement execute function public.backlink_mark_message_block_refs();
create trigger backlink_mark_message_block_refs_truncate before truncate on public.message_block_refs
  for each statement execute function public.backlink_mark_truncate();

create trigger backlink_mark_ask_blocks_insert after insert on public.ask_blocks
  referencing new table as new_rows
  for each statement execute function public.backlink_mark_ask_blocks();
create trigger backlink_mark_ask_blocks_update after update on public.ask_blocks
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.backlink_mark_ask_blocks();
create trigger backlink_mark_ask_blocks_delete after delete on public.ask_blocks
  referencing old table as old_rows
  for each statement execute function public.backlink_mark_ask_blocks();
create trigger backlink_mark_ask_blocks_truncate before truncate on public.ask_blocks
  for each statement execute function public.backlink_mark_truncate();

create trigger backlink_mark_ask_block_refs_insert after insert on public.ask_block_refs
  referencing new table as new_rows
  for each statement execute function public.backlink_mark_ask_block_refs();
create trigger backlink_mark_ask_block_refs_update after update on public.ask_block_refs
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.backlink_mark_ask_block_refs();
create trigger backlink_mark_ask_block_refs_delete after delete on public.ask_block_refs
  referencing old table as old_rows
  for each statement execute function public.backlink_mark_ask_block_refs();
create trigger backlink_mark_ask_block_refs_truncate before truncate on public.ask_block_refs
  for each statement execute function public.backlink_mark_truncate();

create trigger backlink_mark_refs_insert after insert on public.refs
  referencing new table as new_rows
  for each statement execute function public.backlink_mark_refs();
create trigger backlink_mark_refs_update after update on public.refs
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.backlink_mark_refs();
create trigger backlink_mark_refs_delete after delete on public.refs
  referencing old table as old_rows
  for each statement execute function public.backlink_mark_refs();
create trigger backlink_mark_refs_truncate before truncate on public.refs
  for each statement execute function public.backlink_mark_truncate();

create trigger backlink_mark_graph_tuples_insert after insert on public.graph_tuples
  referencing new table as new_rows
  for each statement execute function public.backlink_mark_graph_tuples();
create trigger backlink_mark_graph_tuples_update after update on public.graph_tuples
  referencing old table as old_rows new table as new_rows
  for each statement execute function public.backlink_mark_graph_tuples();
create trigger backlink_mark_graph_tuples_delete after delete on public.graph_tuples
  referencing old table as old_rows
  for each statement execute function public.backlink_mark_graph_tuples();
create trigger backlink_mark_graph_tuples_truncate before truncate on public.graph_tuples
  for each statement execute function public.backlink_mark_truncate();
