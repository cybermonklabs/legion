-- 20261220130000_issue_backlink_counts.up.sql — the tables and the functions of the issue's
-- backlink count kept in the background. The fourteen migrations after it, 20261220130001 to
-- 20261220130014, create the triggers that run the functions and mark, in the same transaction,
-- every write of what the count counts, one counted relation each.
--
-- Why it exists. The issue read counts what references the issue with refs.backlinkCountSQL
-- inside the read, and on the largest issues of production that one statement takes hundreds of
-- milliseconds warm and seconds cold, far past what the read may take. The count changes far less
-- often than it is read, so it is kept in the background: each write leaves a mark naming what it
-- changed, and a worker counts each named issue again after the write has committed, with the
-- same statement, and stores the count. This migration makes the tables the worker and the read
-- keep that in, and the functions of the marks.
--
-- The tables:
--
--   - issue_backlink_count_definitions, one row per definition: the identity of what the stored
--     counts count (the build's statement, its constants and what it reads, and the catalog's
--     fingerprint of that, issue_backlink_count_fingerprint_of below), with when it was registered,
--     last seen, filled and swept. catalog_rows is G2's database-local oid/xmin stamp, stored
--     outside that identity: the read compares it first, without deparsing definitions, and falls
--     back to the full fingerprint where it differs. Registration and the identity timer refresh
--     it from the same observation as the full fingerprint.
--   - issue_backlink_marks, the raw marks, an inbox: one row per write statement that changed what
--     the count reads, with the relation, the operation, the issues the changed rows name (issues,
--     sorted and distinct) and the other nodes they name (nodes, a jsonb array of [kind, id]
--     pairs, so a pair stays a pair, sorted and distinct). Only the triggers and the two functions
--     below write it.
--   - issue_backlink_mark_queue, each definition's pending raw marks, one row per (definition, raw
--     mark), with the mark's at, issues and nodes as it was written, so each definition expands
--     them with its own build. A worker moves each committed raw mark out of the inbox into the
--     queue of every registered definition in one statement, under the lock registration takes,
--     and each definition's worker deletes its own rows in the transaction that writes its issue
--     marks of them. Its primary key serves that worker's read of its own rows, and its index on
--     (definition_id, at) the report's oldest mark of one definition.
--   - issue_backlink_issue_marks, one definition's debt for one issue, one row per (issue, raw
--     mark), made when it takes the raw mark from its queue; at is the raw mark's.
--   - issue_backlink_count_claims, one row per issue, shared by every definition: the row a worker
--     locks while it counts the issue, so two workers, of one definition or of two, never count
--     one issue at once.
--   - issue_backlink_counts, the stored counts: one row per issue, definition and part, only for
--     a completed count. Part '' is the count for a reader who is the author of no node; a part
--     'author:<key>' holds what that author's own nodes add, and a part 'credential:<credential>'
--     what the interactions that credential asked add, the only three forms the check admits.
--   - issue_backlink_count_reports, one row for each report of a definition's queue by a process.
--
-- A mark holds no foreign key to a claim, an issue mark or a count, and the triggers update no
-- row: a write appends its mark and waits on nothing a worker holds, and two writes into one
-- issue do not wait for each other at a mark. The claims and the counts hold no foreign key to
-- issues either, since the count of an issue a write removed is deleted by the worker that counts
-- it.
--
-- The raw marks' vacuum settings are search_coverage_deltas' (20261124011834): the workers
-- delete each mark as soon as they distribute it, so the table's dead rows grow while its live
-- rows stay near zero, and with autovacuum_vacuum_scale_factor = 0 it is vacuumed after every
-- 10,000 dead rows, whatever its size. Its analyze and insert settings are its own (the comment
-- on the table).
--
-- The marks. The count reads 14 relations through its arms and the three SQL functions it
-- calls (block_ref_listed, block_pointer_targets, user_threads_login, which reads none), and no
-- view; none of them is partitioned. Each carries four triggers, named
-- issue_backlink_mark_<relation>_<event>, which a migration of their own creates (What it locks,
-- below):
--
--   - after insert, after update and after delete, for each statement, with the statement's
--     transition rows (new_rows, old_rows); Postgres takes transition tables only on a trigger of
--     one event and with no column list, so these are three triggers running one function,
--     issue_backlink_mark_<relation>(). It reads the transition rows alone and inserts at most one
--     raw mark: the issues the changed rows name themselves, and the nodes they name that are no
--     issue (the source of a link, a node, a block and its join key), from the old rows and the
--     new ones; none when they name nothing. An update marks only the rows whose columns the
--     count reads changed, both ways and counted as a multiset, so an update of an issue's title
--     or of a node's made_at leaves no mark. It notifies dispatch_issue_backlink_marks only when it
--     inserted a mark. A cascaded delete fires the child's own delete trigger with the rows it
--     deleted, as 20261117025907 relies on too. COPY fires the insert trigger, and an upsert
--     both the insert and the update one.
--   - before truncate, for each statement, with no transition table: issue_backlink_mark_truncate()
--     inserts one raw mark naming every issue, read before a truncate of issues itself empties
--     it, so the worker counts every issue again with no sweep.
--
-- What each relation's rows name is refs.backlinkMarkedRelations, the Go table each
-- issue_backlink_mark_<relation>() is written from (refs.backlinkMarkFunction), and the worker
-- turns a node into its issues in its own snapshot, after the write committed: a lookup inside the
-- writer's transaction could miss a link another transaction adds at the same moment.
-- refs' TestTriggerInventoryFromIssueStatement reads the relations, columns and functions the
-- statement reads from Postgres itself (pg_depend) and holds every relation, and each of its
-- partitions, to its four triggers and its function to that text, and
-- TestEveryCountedWriteLeavesItsMark holds each mark to what its write changed.
--
-- The two functions that write a raw mark outside a trigger, relation '' and op the reason they
-- are given: issue_backlink_mark_issues(keys, reason) names the keys it is given, for the sweep and
-- the repairs; issue_backlink_mark_every_issue(reason) names every key of issues and every
-- issue_key with a stored count, so a key a bulk load removed from issues is counted too and loses
-- its count, for a restore or a bulk load with the triggers off.
-- issue_backlink_mark_issues(text[], text) shares its name with the trigger function of issues,
-- issue_backlink_mark_issues(), which takes no argument: the trigger functions are named by their
-- relation, and Postgres tells the two apart by their arguments.
--
-- issue_backlink_count_fingerprint_of(relations, views, functions) is the catalog's part of a
-- definition: the md5 of, in name order, each listed relation's kind and its listed columns
-- (name, type, not null), each listed view's kind, columns and pg_get_viewdef, each listed
-- function's pg_get_functiondef, each issue_backlink_mark_* trigger's pg_get_triggerdef and its
-- function's pg_get_functiondef, and its own definition. A relation is listed as
-- `relation:column,column,...`, a view by its name and a function as `name(argument types)`, each
-- in public; an object that does not exist is hashed as missing. It reads every object by name and
-- hashes no oid, so two databases with one schema answer one value, and a migration that changes
-- nothing a build's statement reads (a new table, a column the statement does not read) leaves
-- that build's fingerprint as it was. refs' backlinkCountRelations, backlinkCountViews and
-- backlinkCountFunctions are the lists the build's own statement reads.
--
-- The reads of one definition's rows. Every definition's rows share issue_backlink_mark_queue and
-- issue_backlink_issue_marks, and each read a worker, a report or the sweep makes of them names one
-- definition. A plan made from statistics that ANALYZE took while that definition held a large
-- share of a table, or a generic plan, which is planned with no value, can read the definition's
-- rows by a sequential scan of every definition's, so a definition retained with no worker would
-- cost each pass of a live one every row it retains. Each such read is therefore a function below
-- that sets enable_seqscan = off for its call alone, so the planner reads the definition's rows
-- through the table's primary key, whose first column is definition_id, or the queue's index on
-- (definition_id, at), whatever the statistics and the plan:
--
--   - issue_backlink_queue_take(definition, batch), the take, with its limit, its key order and its
--     lock inside the call;
--   - issue_backlink_issues_owed(definition, batch), a pass's list of the issues it owes a count;
--   - issue_backlink_issue_marks_of(definition, issue), a count's read of its issue marks of one
--     issue;
--   - issue_backlink_owes_issue(definition, issue), the sweep's probe of what it owes of one issue;
--   - issue_backlink_queue_oldest(definition) and issue_backlink_issue_marks_oldest(definition),
--     the report's own oldest mark and count of each table;
--   - issue_backlink_oldest_owed_at(definition), the oldest mark of both for the report's fixed
--     query, which shares no SQL with the report's own two.
--
-- A function's SET clause holds only for its call, and Postgres inlines no function that has one,
-- so the calling connection's setting is the same after the call, and every other statement, the
-- count among them, keeps its connection's plan settings. The reads of the shared inbox stay
-- outside these functions, and so do the expansion and the deletes, which name each mark id.
-- refs' requireBacklinkReadsBounded holds each read to the definition's own rows, with each
-- table's statistics taken while the definition held its share of it, under force_custom_plan
-- and force_generic_plan alike, and holds the connection's enable_seqscan to what it was before.
--
-- The triggers are ordinary triggers, so a write under session_replication_role = replica (a restore, a
-- logical-replication apply) or with `alter table … disable trigger user` fires none of them, and
-- such a write ends by calling issue_backlink_mark_every_issue. Logical replication into these
-- relations is not supported: its apply fires row triggers and not statement triggers.
--
-- Every name is written with its schema and every function the bodies call with pg_catalog, as
-- 20261124011834 writes its own: these functions run under the caller's search_path.
--
-- What it locks. This migration creates tables, an index on one of them and functions, and locks
-- no existing table above ACCESS SHARE: its foreign keys reference a table it creates, and a
-- function's creation takes no lock above ACCESS SHARE, so no reader or writer of the server
-- waits for it. The seven new tables no other session can reach before the commit. It sets the
-- lock_timeout every migration of the count sets, so a lock wait it meets anyway ends its attempt
-- as theirs does.
--
-- Each counted relation's four triggers are a migration of their own after this one, in one fixed
-- order, the store's lock order (api/inbox_read.go's markInboxReadThreads, which
-- store/storetest/lockstep/sites.go holds every writer of the store to): graph_nodes first, since
-- every writer writes a node before the row that names it; then the rows that project it, in the
-- order one write reaches them, issues, issue_links, artifacts, document_blocks, block_refs, then
-- each item's blocks before its block refs (comment_blocks, comment_block_refs, message_blocks,
-- message_block_refs, ask_blocks, ask_block_refs), then refs, which a re-index replaces after the
-- blocks (refs.replaceRefs after refs.IndexBlocks); and graph_tuples last, since a tuple is
-- appended after the event that causes it. Each create trigger takes SHARE ROW EXCLUSIVE on its
-- relation and holds it to the migration's commit: a read of the relation waits for nothing, and
-- a write of it waits for that commit. The runner commits each migration in a transaction of its
-- own, so no migration holds one counted relation's lock while it waits for another's: one
-- transaction of a writer writes several of them, in an order of its own, and the release before
-- serves while the migrations run, so one migration that held the lock of one while it waited for
-- another's would wait on a writer that waits on it. Each sets a lock_timeout of
-- 500 ms: while its request waits for a writer already in flight, every later writer of the
-- relation queues behind it, so the bound keeps that queue to half a second, and the runner
-- tries the migration again within its lock-timeout retry budget, then at the next boot. An
-- autovacuum of the relation does not hold up the statements: before they run, pgmigrate takes
-- SHARE UPDATE EXCLUSIVE on it under its first-lock bound (pgmigrate.FirstLockTimeout, 2 s), which
-- is longer than deadlock_timeout, so Postgres cancels a routine autovacuum that holds it, and once
-- the first lock is held no autovacuum holds up the statements. The store's
-- TestTheBacklinkCountMigrationsLockOneTableEach and
-- TestTheBacklinkCountMigrationsApplyBesideWritesInBothLockOrders hold the fifteen to this.
--
-- Between two of the fifteen, a write of a relation whose triggers exist is marked and a write of
-- one whose triggers do not exist yet is not. No definition counts across that gap: a server of
-- this release migrates before it serves, so it registers its definition once the last trigger
-- exists, and that definition's fill counts every issue in snapshots taken after it (refs'
-- backlink_fill.go), which hold every write the triggers did not mark.
--
-- During a roll and after one. The release before this one neither reads nor writes the new
-- tables, and the triggers are the database's, so its writes are marked as well, and the next
-- worker counts them. Rolled back past this release, the triggers stay and keep inserting raw
-- marks that no worker takes, one for each write statement that changes what the count reads,
-- until a release with the worker runs again.
set local lock_timeout = '500ms';

create table public.issue_backlink_count_definitions (
  id text primary key,
  build_hash text not null,
  catalog_fingerprint text not null,
  catalog_rows text not null,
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

-- This table is a queue. Each vacuum or analyze makes every connection plan each mark
-- function's insert again. Beside the header's vacuum floor, autovacuum analyzes the queue only
-- after 10,000 changes and never vacuums it for inserts alone, and the server's cap on the vacuum
-- threshold, autovacuum_vacuum_max_threshold (100,000,000 by default), stays above that floor.
-- TestTheMarksQueueIsVacuumedAndAnalyzedOnlyAfterTenThousandChanges holds these bounds.
create table public.issue_backlink_marks (
  id bigint generated always as identity primary key,
  at timestamptz not null default pg_catalog.clock_timestamp(),
  relation text not null,
  op text not null,
  issues text[] not null,
  nodes jsonb not null
) with (
  autovacuum_vacuum_scale_factor = 0,
  autovacuum_vacuum_threshold = 10000,
  autovacuum_vacuum_insert_threshold = -1,
  autovacuum_analyze_threshold = 10000,
  autovacuum_analyze_scale_factor = 0
);

create table public.issue_backlink_mark_queue (
  definition_id text not null references public.issue_backlink_count_definitions (id) on delete cascade,
  mark_id bigint not null,
  at timestamptz not null,
  issues text[] not null,
  nodes jsonb not null,
  primary key (definition_id, mark_id)
);

create index issue_backlink_mark_queue_definition_at on public.issue_backlink_mark_queue (definition_id, at);

create table public.issue_backlink_issue_marks (
  definition_id text not null,
  issue_key text not null,
  mark_id bigint not null,
  at timestamptz not null,
  primary key (definition_id, issue_key, mark_id)
);

create table public.issue_backlink_count_claims (
  issue_key text primary key
);

create table public.issue_backlink_counts (
  issue_key text not null,
  definition_id text not null,
  part text not null check (part = '' or part like 'author:%' or part like 'credential:%'),
  count bigint not null,
  counted_at timestamptz not null,
  first_counted_at timestamptz not null,
  generation bigint not null,
  primary key (issue_key, definition_id, part)
);

create table public.issue_backlink_count_reports (
  definition_id text not null references public.issue_backlink_count_definitions (id) on delete cascade,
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
-- A statement trigger fires for a statement that changed no row, so each branch first returns
-- where the statement changed nothing the count reads: an insert or a delete with no transition
-- row, or an update whose old rows, over the counted columns, leave nothing once its new rows are
-- taken away (refs.backlinkMarkFunction says why that one direction is enough).
-- The mark's two lists, the issues and the node pairs, are each read in a pass of their own over
-- the changed rows. An update's marked rows are the old and the new rows of each value of the
-- counted columns whose number of rows the update changed, found as `except all` both ways over
-- those columns, or, for an item's blocks, whose names also read the block's node, by one sort of
-- the two sides partitioned by them: null-safe either way, and with no join of the two sides,
-- whose `is not distinct from` could not be hashed. The mark insert writes the relation's name as
-- a literal, so no statement of a function takes a parameter: each is planned as a generic plan
-- on its first execution on a connection, and that plan is reused until Postgres invalidates it,
-- as after a schema or statistics change (refs.TestEachMarkStatementIsPlannedOnceOnAConnection).
create function public.issue_backlink_mark_artifacts() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    if not exists (select from new_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'artifacts', 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (r.issue_key)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('artifact', r.ref_key), ('artifact-id', r.id::text)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'artifacts', 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (r.issue_key)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('artifact', r.ref_key), ('artifact-id', r.id::text)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    if not exists (select o.id, o.issue_key, o.ref_key from old_rows o
        except all select n.id, n.issue_key, n.ref_key from new_rows n) then
      return null;
    end if;
    with moved as ((select o.id, o.issue_key, o.ref_key from old_rows o
        except all select n.id, n.issue_key, n.ref_key from new_rows n)
      union all (select n.id, n.issue_key, n.ref_key from new_rows n
        except all select o.id, o.issue_key, o.ref_key from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'artifacts', 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (r.issue_key)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('artifact', r.ref_key), ('artifact-id', r.id::text)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    with moved as ((select o.id, o.issue_key, o.ref_key from old_rows o
        except all select n.id, n.issue_key, n.ref_key from new_rows n)
      union all (select n.id, n.issue_key, n.ref_key from new_rows n
        except all select o.id, o.issue_key, o.ref_key from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'artifacts', 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (r.issue_key)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('artifact', r.ref_key), ('artifact-id', r.id::text)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    if not exists (select from old_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'artifacts', 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (r.issue_key)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('artifact', r.ref_key), ('artifact-id', r.id::text)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'artifacts', 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (r.issue_key)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('artifact', r.ref_key), ('artifact-id', r.id::text)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_issue_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.issue_backlink_mark_ask_block_refs() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    if not exists (select from new_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'ask_block_refs', 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('ask_block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'ask_block_refs', 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('ask_block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    if not exists (select o.ask_id, o.block_id, o.from_node, o.to_id, o.to_kind from old_rows o
        except all select n.ask_id, n.block_id, n.from_node, n.to_id, n.to_kind from new_rows n) then
      return null;
    end if;
    with moved as ((select o.ask_id, o.block_id, o.from_node, o.to_id, o.to_kind from old_rows o
        except all select n.ask_id, n.block_id, n.from_node, n.to_id, n.to_kind from new_rows n)
      union all (select n.ask_id, n.block_id, n.from_node, n.to_id, n.to_kind from new_rows n
        except all select o.ask_id, o.block_id, o.from_node, o.to_id, o.to_kind from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'ask_block_refs', 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('ask_block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    with moved as ((select o.ask_id, o.block_id, o.from_node, o.to_id, o.to_kind from old_rows o
        except all select n.ask_id, n.block_id, n.from_node, n.to_id, n.to_kind from new_rows n)
      union all (select n.ask_id, n.block_id, n.from_node, n.to_id, n.to_kind from new_rows n
        except all select o.ask_id, o.block_id, o.from_node, o.to_id, o.to_kind from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'ask_block_refs', 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('ask_block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    if not exists (select from old_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'ask_block_refs', 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('ask_block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'ask_block_refs', 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('ask_block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_issue_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.issue_backlink_mark_ask_blocks() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    if not exists (select from new_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'ask_blocks', 'insert', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('ask_block', r.node_id), ('ask_block_key', r.ask_id::text || '/' || r.block_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'ask_blocks', 'insert', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('ask_block', r.node_id), ('ask_block_key', r.ask_id::text || '/' || r.block_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    if not exists (select o.ask_id, o.block_id, o.position from old_rows o
        except all select n.ask_id, n.block_id, n.position from new_rows n) then
      return null;
    end if;
    with moved as (select s.ask_id, s.block_id, s.position, s.node_id
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.ask_id, w.block_id, w.position) as moved
              from (select 1 as side, o.ask_id, o.block_id, o.position, o.node_id from old_rows o
                    union all select -1 as side, n.ask_id, n.block_id, n.position, n.node_id from new_rows n) w) s
        where s.moved <> 0)
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'ask_blocks', 'update', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('ask_block', r.node_id), ('ask_block_key', r.ask_id::text || '/' || r.block_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    with moved as (select s.ask_id, s.block_id, s.position, s.node_id
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.ask_id, w.block_id, w.position) as moved
              from (select 1 as side, o.ask_id, o.block_id, o.position, o.node_id from old_rows o
                    union all select -1 as side, n.ask_id, n.block_id, n.position, n.node_id from new_rows n) w) s
        where s.moved <> 0)
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'ask_blocks', 'update', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('ask_block', r.node_id), ('ask_block_key', r.ask_id::text || '/' || r.block_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    if not exists (select from old_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'ask_blocks', 'delete', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('ask_block', r.node_id), ('ask_block_key', r.ask_id::text || '/' || r.block_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'ask_blocks', 'delete', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('ask_block', r.node_id), ('ask_block_key', r.ask_id::text || '/' || r.block_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_issue_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.issue_backlink_mark_block_refs() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    if not exists (select from new_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'block_refs', 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'block_refs', 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    if not exists (select o.artifact_id, o.from_node, o.kind, o.node_address, o.node_kind, o.to_id, o.to_kind, o.to_types from old_rows o
        except all select n.artifact_id, n.from_node, n.kind, n.node_address, n.node_kind, n.to_id, n.to_kind, n.to_types from new_rows n) then
      return null;
    end if;
    with moved as ((select o.artifact_id, o.from_node, o.kind, o.node_address, o.node_kind, o.to_id, o.to_kind, o.to_types from old_rows o
        except all select n.artifact_id, n.from_node, n.kind, n.node_address, n.node_kind, n.to_id, n.to_kind, n.to_types from new_rows n)
      union all (select n.artifact_id, n.from_node, n.kind, n.node_address, n.node_kind, n.to_id, n.to_kind, n.to_types from new_rows n
        except all select o.artifact_id, o.from_node, o.kind, o.node_address, o.node_kind, o.to_id, o.to_kind, o.to_types from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'block_refs', 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    with moved as ((select o.artifact_id, o.from_node, o.kind, o.node_address, o.node_kind, o.to_id, o.to_kind, o.to_types from old_rows o
        except all select n.artifact_id, n.from_node, n.kind, n.node_address, n.node_kind, n.to_id, n.to_kind, n.to_types from new_rows n)
      union all (select n.artifact_id, n.from_node, n.kind, n.node_address, n.node_kind, n.to_id, n.to_kind, n.to_types from new_rows n
        except all select o.artifact_id, o.from_node, o.kind, o.node_address, o.node_kind, o.to_id, o.to_kind, o.to_types from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'block_refs', 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    if not exists (select from old_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'block_refs', 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'block_refs', 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_issue_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.issue_backlink_mark_comment_block_refs() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    if not exists (select from new_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'comment_block_refs', 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('comment_block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'comment_block_refs', 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('comment_block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    if not exists (select o.block_id, o.comment_id, o.from_node, o.to_id, o.to_kind from old_rows o
        except all select n.block_id, n.comment_id, n.from_node, n.to_id, n.to_kind from new_rows n) then
      return null;
    end if;
    with moved as ((select o.block_id, o.comment_id, o.from_node, o.to_id, o.to_kind from old_rows o
        except all select n.block_id, n.comment_id, n.from_node, n.to_id, n.to_kind from new_rows n)
      union all (select n.block_id, n.comment_id, n.from_node, n.to_id, n.to_kind from new_rows n
        except all select o.block_id, o.comment_id, o.from_node, o.to_id, o.to_kind from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'comment_block_refs', 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('comment_block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    with moved as ((select o.block_id, o.comment_id, o.from_node, o.to_id, o.to_kind from old_rows o
        except all select n.block_id, n.comment_id, n.from_node, n.to_id, n.to_kind from new_rows n)
      union all (select n.block_id, n.comment_id, n.from_node, n.to_id, n.to_kind from new_rows n
        except all select o.block_id, o.comment_id, o.from_node, o.to_id, o.to_kind from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'comment_block_refs', 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('comment_block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    if not exists (select from old_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'comment_block_refs', 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('comment_block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'comment_block_refs', 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('comment_block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_issue_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.issue_backlink_mark_comment_blocks() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    if not exists (select from new_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'comment_blocks', 'insert', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('comment_block', r.node_id), ('comment_block_key', r.comment_id::text || '/' || r.block_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'comment_blocks', 'insert', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('comment_block', r.node_id), ('comment_block_key', r.comment_id::text || '/' || r.block_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    if not exists (select o.block_id, o.comment_id, o.position from old_rows o
        except all select n.block_id, n.comment_id, n.position from new_rows n) then
      return null;
    end if;
    with moved as (select s.block_id, s.comment_id, s.position, s.node_id
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.block_id, w.comment_id, w.position) as moved
              from (select 1 as side, o.block_id, o.comment_id, o.position, o.node_id from old_rows o
                    union all select -1 as side, n.block_id, n.comment_id, n.position, n.node_id from new_rows n) w) s
        where s.moved <> 0)
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'comment_blocks', 'update', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('comment_block', r.node_id), ('comment_block_key', r.comment_id::text || '/' || r.block_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    with moved as (select s.block_id, s.comment_id, s.position, s.node_id
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.block_id, w.comment_id, w.position) as moved
              from (select 1 as side, o.block_id, o.comment_id, o.position, o.node_id from old_rows o
                    union all select -1 as side, n.block_id, n.comment_id, n.position, n.node_id from new_rows n) w) s
        where s.moved <> 0)
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'comment_blocks', 'update', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('comment_block', r.node_id), ('comment_block_key', r.comment_id::text || '/' || r.block_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    if not exists (select from old_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'comment_blocks', 'delete', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('comment_block', r.node_id), ('comment_block_key', r.comment_id::text || '/' || r.block_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'comment_blocks', 'delete', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('comment_block', r.node_id), ('comment_block_key', r.comment_id::text || '/' || r.block_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_issue_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.issue_backlink_mark_document_blocks() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    if not exists (select from new_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'document_blocks', 'insert', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('block', r.node_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'document_blocks', 'insert', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('block', r.node_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    if not exists (select o.node_id, o.type from old_rows o
        except all select n.node_id, n.type from new_rows n) then
      return null;
    end if;
    with moved as ((select o.node_id, o.type from old_rows o
        except all select n.node_id, n.type from new_rows n)
      union all (select n.node_id, n.type from new_rows n
        except all select o.node_id, o.type from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'document_blocks', 'update', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('block', r.node_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    with moved as ((select o.node_id, o.type from old_rows o
        except all select n.node_id, n.type from new_rows n)
      union all (select n.node_id, n.type from new_rows n
        except all select o.node_id, o.type from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'document_blocks', 'update', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('block', r.node_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    if not exists (select from old_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'document_blocks', 'delete', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('block', r.node_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'document_blocks', 'delete', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('block', r.node_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_issue_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.issue_backlink_mark_graph_nodes() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    if not exists (select from new_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'graph_nodes', 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (case when r.kind = 'issue' then r.id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values (r.kind, r.id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'graph_nodes', 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (case when r.kind = 'issue' then r.id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values (r.kind, r.id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    if not exists (select o.attributes, o.id, o.kind, o.made_by, o.state, o.visibility from old_rows o
        except all select n.attributes, n.id, n.kind, n.made_by, n.state, n.visibility from new_rows n) then
      return null;
    end if;
    with moved as ((select o.attributes, o.id, o.kind, o.made_by, o.state, o.visibility from old_rows o
        except all select n.attributes, n.id, n.kind, n.made_by, n.state, n.visibility from new_rows n)
      union all (select n.attributes, n.id, n.kind, n.made_by, n.state, n.visibility from new_rows n
        except all select o.attributes, o.id, o.kind, o.made_by, o.state, o.visibility from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'graph_nodes', 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (case when r.kind = 'issue' then r.id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values (r.kind, r.id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    with moved as ((select o.attributes, o.id, o.kind, o.made_by, o.state, o.visibility from old_rows o
        except all select n.attributes, n.id, n.kind, n.made_by, n.state, n.visibility from new_rows n)
      union all (select n.attributes, n.id, n.kind, n.made_by, n.state, n.visibility from new_rows n
        except all select o.attributes, o.id, o.kind, o.made_by, o.state, o.visibility from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'graph_nodes', 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (case when r.kind = 'issue' then r.id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values (r.kind, r.id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    if not exists (select from old_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'graph_nodes', 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (case when r.kind = 'issue' then r.id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values (r.kind, r.id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'graph_nodes', 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (case when r.kind = 'issue' then r.id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values (r.kind, r.id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_issue_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.issue_backlink_mark_graph_tuples() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    if not exists (select from new_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'graph_tuples', 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values (r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'graph_tuples', 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values (r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    if not exists (select o.asserted, o.from_id, o.from_kind, o.kind, o.seq, o.to_id, o.to_kind from old_rows o
        except all select n.asserted, n.from_id, n.from_kind, n.kind, n.seq, n.to_id, n.to_kind from new_rows n) then
      return null;
    end if;
    with moved as ((select o.asserted, o.from_id, o.from_kind, o.kind, o.seq, o.to_id, o.to_kind from old_rows o
        except all select n.asserted, n.from_id, n.from_kind, n.kind, n.seq, n.to_id, n.to_kind from new_rows n)
      union all (select n.asserted, n.from_id, n.from_kind, n.kind, n.seq, n.to_id, n.to_kind from new_rows n
        except all select o.asserted, o.from_id, o.from_kind, o.kind, o.seq, o.to_id, o.to_kind from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'graph_tuples', 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values (r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    with moved as ((select o.asserted, o.from_id, o.from_kind, o.kind, o.seq, o.to_id, o.to_kind from old_rows o
        except all select n.asserted, n.from_id, n.from_kind, n.kind, n.seq, n.to_id, n.to_kind from new_rows n)
      union all (select n.asserted, n.from_id, n.from_kind, n.kind, n.seq, n.to_id, n.to_kind from new_rows n
        except all select o.asserted, o.from_id, o.from_kind, o.kind, o.seq, o.to_id, o.to_kind from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'graph_tuples', 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values (r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    if not exists (select from old_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'graph_tuples', 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values (r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'graph_tuples', 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values (r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_issue_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.issue_backlink_mark_issue_links() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    if not exists (select from new_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'issue_links', 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (case when r.kind = 'blocked_by' then r.target_key end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('issue', r.issue_key)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'issue_links', 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (case when r.kind = 'blocked_by' then r.target_key end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('issue', r.issue_key)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    if not exists (select o.issue_key, o.kind, o.target_key from old_rows o
        except all select n.issue_key, n.kind, n.target_key from new_rows n) then
      return null;
    end if;
    with moved as ((select o.issue_key, o.kind, o.target_key from old_rows o
        except all select n.issue_key, n.kind, n.target_key from new_rows n)
      union all (select n.issue_key, n.kind, n.target_key from new_rows n
        except all select o.issue_key, o.kind, o.target_key from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'issue_links', 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (case when r.kind = 'blocked_by' then r.target_key end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('issue', r.issue_key)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    with moved as ((select o.issue_key, o.kind, o.target_key from old_rows o
        except all select n.issue_key, n.kind, n.target_key from new_rows n)
      union all (select n.issue_key, n.kind, n.target_key from new_rows n
        except all select o.issue_key, o.kind, o.target_key from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'issue_links', 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (case when r.kind = 'blocked_by' then r.target_key end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('issue', r.issue_key)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    if not exists (select from old_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'issue_links', 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (case when r.kind = 'blocked_by' then r.target_key end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('issue', r.issue_key)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'issue_links', 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (case when r.kind = 'blocked_by' then r.target_key end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('issue', r.issue_key)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_issue_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.issue_backlink_mark_issues() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    if not exists (select from new_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'issues', 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (r.key), (r.parent_key)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('issue', r.key)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'issues', 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (r.key), (r.parent_key)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('issue', r.key)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    if not exists (select o.key, o.parent_key from old_rows o
        except all select n.key, n.parent_key from new_rows n) then
      return null;
    end if;
    with moved as ((select o.key, o.parent_key from old_rows o
        except all select n.key, n.parent_key from new_rows n)
      union all (select n.key, n.parent_key from new_rows n
        except all select o.key, o.parent_key from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'issues', 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (r.key), (r.parent_key)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('issue', r.key)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    with moved as ((select o.key, o.parent_key from old_rows o
        except all select n.key, n.parent_key from new_rows n)
      union all (select n.key, n.parent_key from new_rows n
        except all select o.key, o.parent_key from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'issues', 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (r.key), (r.parent_key)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('issue', r.key)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    if not exists (select from old_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'issues', 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (r.key), (r.parent_key)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('issue', r.key)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'issues', 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (r.key), (r.parent_key)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('issue', r.key)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_issue_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.issue_backlink_mark_message_block_refs() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    if not exists (select from new_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'message_block_refs', 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('message_block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'message_block_refs', 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('message_block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    if not exists (select o.block_id, o.from_node, o.message_id, o.to_id, o.to_kind from old_rows o
        except all select n.block_id, n.from_node, n.message_id, n.to_id, n.to_kind from new_rows n) then
      return null;
    end if;
    with moved as ((select o.block_id, o.from_node, o.message_id, o.to_id, o.to_kind from old_rows o
        except all select n.block_id, n.from_node, n.message_id, n.to_id, n.to_kind from new_rows n)
      union all (select n.block_id, n.from_node, n.message_id, n.to_id, n.to_kind from new_rows n
        except all select o.block_id, o.from_node, o.message_id, o.to_id, o.to_kind from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'message_block_refs', 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('message_block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    with moved as ((select o.block_id, o.from_node, o.message_id, o.to_id, o.to_kind from old_rows o
        except all select n.block_id, n.from_node, n.message_id, n.to_id, n.to_kind from new_rows n)
      union all (select n.block_id, n.from_node, n.message_id, n.to_id, n.to_kind from new_rows n
        except all select o.block_id, o.from_node, o.message_id, o.to_id, o.to_kind from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'message_block_refs', 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('message_block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    if not exists (select from old_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'message_block_refs', 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('message_block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'message_block_refs', 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('message_block', case when r.to_kind <> 'issue' then r.from_node end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_issue_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.issue_backlink_mark_message_blocks() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    if not exists (select from new_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'message_blocks', 'insert', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('message_block', r.node_id), ('message_block_key', r.message_id::text || '/' || r.block_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'message_blocks', 'insert', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values ('message_block', r.node_id), ('message_block_key', r.message_id::text || '/' || r.block_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    if not exists (select o.block_id, o.message_id, o.position from old_rows o
        except all select n.block_id, n.message_id, n.position from new_rows n) then
      return null;
    end if;
    with moved as (select s.block_id, s.message_id, s.position, s.node_id
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.block_id, w.message_id, w.position) as moved
              from (select 1 as side, o.block_id, o.message_id, o.position, o.node_id from old_rows o
                    union all select -1 as side, n.block_id, n.message_id, n.position, n.node_id from new_rows n) w) s
        where s.moved <> 0)
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'message_blocks', 'update', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('message_block', r.node_id), ('message_block_key', r.message_id::text || '/' || r.block_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    with moved as (select s.block_id, s.message_id, s.position, s.node_id
        from (select w.*, pg_catalog.sum(w.side) over (partition by w.block_id, w.message_id, w.position) as moved
              from (select 1 as side, o.block_id, o.message_id, o.position, o.node_id from old_rows o
                    union all select -1 as side, n.block_id, n.message_id, n.position, n.node_id from new_rows n) w) s
        where s.moved <> 0)
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'message_blocks', 'update', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values ('message_block', r.node_id), ('message_block_key', r.message_id::text || '/' || r.block_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    if not exists (select from old_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'message_blocks', 'delete', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('message_block', r.node_id), ('message_block_key', r.message_id::text || '/' || r.block_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'message_blocks', 'delete', m.issues, m.nodes
    from (select '{}'::text[] as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values ('message_block', r.node_id), ('message_block_key', r.message_id::text || '/' || r.block_id)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_issue_backlink_marks', '');
  end if;
  return null;
end $$;

create function public.issue_backlink_mark_refs() returns trigger
language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    if not exists (select from new_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'refs', 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values (r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'refs', 'insert', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from new_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from new_rows r cross join lateral (values (r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  elsif tg_op = 'UPDATE' then
    if not exists (select o.from_id, o.from_kind, o.kind, o.to_id, o.to_kind from old_rows o
        except all select n.from_id, n.from_kind, n.kind, n.to_id, n.to_kind from new_rows n) then
      return null;
    end if;
    with moved as ((select o.from_id, o.from_kind, o.kind, o.to_id, o.to_kind from old_rows o
        except all select n.from_id, n.from_kind, n.kind, n.to_id, n.to_kind from new_rows n)
      union all (select n.from_id, n.from_kind, n.kind, n.to_id, n.to_kind from new_rows n
        except all select o.from_id, o.from_kind, o.kind, o.to_id, o.to_kind from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'refs', 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values (r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    with moved as ((select o.from_id, o.from_kind, o.kind, o.to_id, o.to_kind from old_rows o
        except all select n.from_id, n.from_kind, n.kind, n.to_id, n.to_kind from new_rows n)
      union all (select n.from_id, n.from_kind, n.kind, n.to_id, n.to_kind from new_rows n
        except all select o.from_id, o.from_kind, o.kind, o.to_id, o.to_kind from old_rows o))
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'refs', 'update', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from moved r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from moved r cross join lateral (values (r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  else
    if not exists (select from old_rows) then
      return null;
    end if;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'refs', 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values (r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
    insert into public.issue_backlink_marks (relation, op, issues, nodes)
    select 'refs', 'delete', m.issues, m.nodes
    from (select array(select distinct n.issue collate "C"
                   from old_rows r cross join lateral (values (case when r.to_kind = 'issue' then r.to_id end)) n (issue)
                   where n.issue is not null order by 1) as issues,
                 (select coalesce(pg_catalog.jsonb_agg(pg_catalog.jsonb_build_array(p.kind, p.id) order by p.kind, p.id), '[]')
                  from (select distinct n.kind collate "C" as kind, n.id collate "C" as id
                        from old_rows r cross join lateral (values (r.from_kind, case when r.to_kind <> 'issue' then r.from_id end)) n (kind, id)
                        where n.id is not null) p) as nodes) m
    where pg_catalog.cardinality(m.issues) > 0 or pg_catalog.jsonb_array_length(m.nodes) > 0;
  end if;
  if found then
    perform pg_catalog.pg_notify('dispatch_issue_backlink_marks', '');
  end if;
  return null;
end $$;

-- A truncate of a marked relation, before it empties the relation: one mark naming every issue,
-- read before a truncate of issues itself empties it (refs.backlinkMarkTruncateSource). Postgres
-- runs every before truncate trigger of a statement, a cascade's included, before it empties any
-- table.
create function public.issue_backlink_mark_truncate() returns trigger
language plpgsql as $$
begin
  insert into public.issue_backlink_marks (relation, op, issues, nodes)
  values (tg_table_name, 'truncate', array(select i.key collate "C" from public.issues i order by 1), '[]');
  perform pg_catalog.pg_notify('dispatch_issue_backlink_marks', '');
  return null;
end $$;

-- A mark of the issues keys names, relation '' and op reason, none where it names none: the sweep
-- marks each issue whose stored count it finds to differ, and the repairs the issues they owe.
create function public.issue_backlink_mark_issues(keys text[], reason text) returns void
language plpgsql as $$
begin
  insert into public.issue_backlink_marks (relation, op, issues, nodes)
  select '', reason, m.issues, '[]'
  from (select array(select distinct k collate "C" from pg_catalog.unnest(keys) k where k is not null order by 1) as issues) m
  where pg_catalog.cardinality(m.issues) > 0;
  if found then
    perform pg_catalog.pg_notify('dispatch_issue_backlink_marks', '');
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
create function public.issue_backlink_mark_every_issue(reason text) returns void
language plpgsql as $$
begin
  insert into public.issue_backlink_marks (relation, op, issues, nodes)
  values ('', reason, array(select k.key collate "C"
                            from (select i.key from public.issues i
                                  union select c.issue_key from public.issue_backlink_counts c) k
                            order by 1), '[]');
  perform pg_catalog.pg_notify('dispatch_issue_backlink_marks', '');
end $$;

-- The catalog's part of a definition, over the build's own lists ("The marks" above says what it
-- hashes and in what form each list names its objects). Each part is one line per object, sorted
-- by name in byte order, so no collation of the database orders it otherwise.
create function public.issue_backlink_count_fingerprint_of(relations text[], views text[], functions text[]) returns text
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
    where s.nspname = 'public' and not t.tgisinternal and t.tgname like 'issue\_backlink\_mark\_%'
  )
  select pg_catalog.md5(pg_catalog.concat_ws(E'\n',
    (select pg_catalog.string_agg(line, E'\n' order by name collate "C") from relation_line),
    (select pg_catalog.string_agg(line, E'\n' order by name collate "C") from view_line),
    (select pg_catalog.string_agg(line, E'\n' order by name collate "C") from function_line),
    (select pg_catalog.string_agg(line, E'\n' order by name collate "C") from trigger_line),
    'self ' || pg_catalog.pg_get_functiondef(
      pg_catalog.to_regprocedure('public.issue_backlink_count_fingerprint_of(text[], text[], text[])'))))
$$;

-- The reads of one definition's rows ("The reads of one definition's rows" above says why each
-- sets enable_seqscan = off for its call alone). The take: at most batch of the definition's
-- pending raw marks in its queue, the lowest ids first, each row locked and a row another worker
-- holds skipped (refs.BacklinkWorker.take). It is volatile, as a function that locks rows must be.
create function public.issue_backlink_queue_take(definition text, batch integer) returns setof bigint
language sql set enable_seqscan = off as $$
  select q.mark_id from public.issue_backlink_mark_queue q
  where q.definition_id = definition
  order by q.mark_id limit batch
  for update of q skip locked
$$;

-- The issues the definition owes a count, at most batch of them, the oldest issue mark first, then
-- by key (refs.BacklinkWorker.Pass).
create function public.issue_backlink_issues_owed(definition text, batch integer) returns setof text
language sql stable set enable_seqscan = off as $$
  select i.issue_key from public.issue_backlink_issue_marks i
  where i.definition_id = definition
  group by i.issue_key order by pg_catalog.min(i.at), i.issue_key limit batch
$$;

-- The definition's issue marks of issue, each with its at, which a count pass acknowledges
-- (refs.BacklinkWorker.countIn).
create function public.issue_backlink_issue_marks_of(definition text, issue text) returns table (mark bigint, marked_at timestamptz)
language sql stable set enable_seqscan = off as $$
  select i.mark_id, i.at from public.issue_backlink_issue_marks i
  where i.definition_id = definition and i.issue_key = issue
$$;

-- Whether the definition owes issue a count by an issue mark, or by a raw mark pending in its own
-- queue that names the issue: the sweep's probe, beside its own read of the shared inbox
-- (refs.BacklinkWorker.sweepIn).
create function public.issue_backlink_owes_issue(definition text, issue text) returns boolean
language sql stable set enable_seqscan = off as $$
  select exists (select 1 from public.issue_backlink_issue_marks i where i.definition_id = definition and i.issue_key = issue)
    or exists (select 1 from public.issue_backlink_mark_queue q where q.definition_id = definition and issue = any(q.issues))
$$;

-- The report's own reads of the definition's oldest mark, each read with no lock: the at of the
-- oldest raw mark pending in its queue, and of its oldest issue mark, null where there is none,
-- each with how many there are (refs.backlinkOldestUntakenSQL, refs.backlinkOldestIssueMarkSQL).
create function public.issue_backlink_queue_oldest(definition text) returns table (oldest_at timestamptz, marks bigint)
language sql stable set enable_seqscan = off as $$
  select (select q.at from public.issue_backlink_mark_queue q where q.definition_id = definition order by q.at limit 1),
    (select pg_catalog.count(*) from public.issue_backlink_mark_queue q where q.definition_id = definition)
$$;

create function public.issue_backlink_issue_marks_oldest(definition text) returns table (oldest_at timestamptz, marks bigint)
language sql stable set enable_seqscan = off as $$
  select (select i.at from public.issue_backlink_issue_marks i where i.definition_id = definition order by i.at limit 1),
    (select pg_catalog.count(*) from public.issue_backlink_issue_marks i where i.definition_id = definition)
$$;

-- The read of the report's fixed query (refs/backlink_queue_age.sql): the oldest at of the raw
-- marks pending in the definition's queue and of its issue marks, null where there is none. It
-- shares no SQL with the report's own two reads above, so a report row whose two ages differ
-- still shows that one of them is wrong.
create function public.issue_backlink_oldest_owed_at(definition text) returns timestamptz
language sql stable set enable_seqscan = off as $$
  select least((select pg_catalog.min(q.at) from public.issue_backlink_mark_queue q where q.definition_id = definition),
    (select pg_catalog.min(i.at) from public.issue_backlink_issue_marks i where i.definition_id = definition))
$$;
