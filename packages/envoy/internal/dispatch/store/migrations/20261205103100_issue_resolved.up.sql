-- replaces: 20261205103100_issue_resolved.up.sql sha256:cddee5ef51515bb7532bb7fa976fb293825c84d90392faa22d560ac62dabaf36
-- 20261205103100_issue_resolved.up.sql — the stored projection of what each issue resolves by
-- its parent chain (its repository, whether that walk ran out of depth, its priority and the
-- priority's source, and the owner of its component attachment), the function that writes it, and
-- the deferred constraint triggers on `issues` that keep it equal to that source. The trigger on
-- its other source, `issue_components`, is migration 20261205103101's.
--
-- `issue_resolved` stores, for each issue, the answer of three walks up `issues.parent_key` that
-- every listing otherwise climbs for each row it lists (api/issue_queries.go's subjects_chain,
-- refs.IssueChainTerm): refs.IssueRepoTerms' `owned` and `too_deep`, refs.IssuePriorityTerms'
-- `priority` and `source`, and the key of the nearest issue of the subject's own project on its
-- chain with an `issue_components` row (api's issueComponentsTerms, `comp_owner.owner_key`).
-- What a reader reads of a row by its key is kept out of the table: the project's default
-- repository (`projects.default_repo`), the owner's mode and reason (`issue_components`) and its
-- members (`issue_component_members`, `components`). The resolved listing texts read it once its
-- fill (20261205103102, store.FillIssueResolved) has recorded itself done (api's listingResolved);
-- the walking and stored texts and the texts at a cut keep the walk, since the table holds the
-- present alone.
--
-- One row per issue, the table's primary key, written by `issue_resolved_recompute` with the walks'
-- own rules, read as each rule stands:
--   - repository: the subject's own `repo`, else that of the nearest issue above it whose every
--     issue up from the subject is of the subject's project and names one, climbing only while no
--     issue below names one (the walk's `repo_open`); `repo_too_deep` where the walk reached 32
--     links up with no repository and a parent still above, which every reader refuses;
--   - priority: the subject's own, else that of the nearest issue above it in any project that has
--     one, climbing only while no issue below has one (`priority_open`); the source is that
--     issue's key where it is not the subject; both null where the chain resolves none;
--   - component owner: the nearest issue, itself first, whose every issue up from the subject is of
--     the subject's project (`in_project`) and which holds an `issue_components` row; null where none.
-- Each walk stops 32 links up (`refs.IssueDepthCap`, `parentDepthCapSQL`), as every walk of the
-- chain does, so a cycle a raced reparent committed still terminates with the walk's own answer.
-- `issue_key` references `issues(key)` with `on delete cascade`, so an issue's delete takes its row
-- with it, and no row outlives its issue for the census to count as a difference from the walks.
-- The table is empty when this creates it, so the key validates no row. An update of a row keeps
-- its key and checks nothing; a row the recompute inserts checks its issue under FOR KEY SHARE,
-- which waits only for a transaction that deletes that issue, changes its key, its project or its
-- number (the columns of `issues`' two unique keys, `key` and `(project_key, number)`, which
-- 0001_init.up.sql's `create table issues` declares and no later migration adds to), or locks its
-- row `for update`. This module does none of those outside its tests, so the check waits on no
-- route's write: no statement runs `delete from issues`; no update of `issues` sets `key`,
-- `project_key` or `number` (api/issue_patch.go's sets name none of them, nor does any other
-- update of the table); and every row lock it takes on `issues` is `for no key update`
-- (store/ownerlock.go's ownerLockExclusive and ownerLockTry, events/broker.go's lockEventOwner,
-- 20261125144002's backfill) or `for share` (ownerlock.go's ownerLockShared, api/issue_create.go's
-- createIssueFrom on the new issue's parent). Its Go code takes them only at the sites
-- api/lock_level_test.go's ownerRowLockSites names, and TestNoForUpdateOnOwnerTables refuses any
-- other row lock on `issues` and every `for update` of it. A recompute that waited on such a write
-- would hold `priority_members_lock` while that write's own recompute waited for it at its commit.
-- `priority_members` declares no key and keeps a deleted issue's rows, which its readers skip by
-- joining each row to its issue.
--
-- `issue_resolved_recompute` is the table's one writer, for the triggers and for the boot fill
-- (store.FillIssueResolved); no Go code writes a row and no script reconciles it. A row depends on
-- the issue's own row, on the rows of the issues up to 32 links above it, and on the
-- `issue_components` rows of those issues, so a write recomputes the issues whose climb reads what
-- it wrote: the written issue and every issue up to 32 links below it. The triggers:
--   - `issues` (here): after insert, the new issue alone, since every issue a transaction inserts
--     is recomputed at its commit by its own row's trigger and an issue moved under a new one fires
--     the update trigger; after an update of `parent_key`, `project_key`, `priority` or `repo` that
--     changes one of them, the issue and its subtree. An event append's update of `issues`
--     (events/broker.go) names none of the four, so the hot write path fires no trigger.
--   - `issue_components` (20261205103101): after insert, delete, and an update of `issue_key`, the
--     issue the row is of and its subtree. A write of a row's mode or reason, or of its members,
--     moves no owner and fires none; api's writeIssueComponents writes an edit between two modes it
--     keeps a row in as an update of that row, so such an edit recomputes nothing.
--
-- Concurrency: two transactions can each change a source the other's recompute reads (a reparent
-- of Y under X beside a repository set on X). The triggers therefore run as deferred constraint
-- triggers (`deferrable initially deferred`), at commit after the writer's statements, and every
-- recompute takes `priority_members_lock` (20261203101732) before it reads a source row, as each
-- batch of the boot fill does. It is that lock and not one of this table's own because the two
-- projections' triggers fire on the same writes in an order that differs between transactions (an
-- issue's insert fires this table's trigger before priority_members', a tuple's insert fires only
-- priority_members'): two locks taken in two orders by two transactions would deadlock, and one lock
-- held to the commit cannot. Under it each recompute sees every transaction committed before it,
-- and a recompute holds no lock a waiting writer holds, so it adds no deadlock.
-- `issue_resolved_recompute` refuses to run outside READ COMMITTED because under REPEATABLE READ or
-- SERIALIZABLE its reads would not see a commit made while it waited for the lock.
--
-- Locks and pre-deploy census: every statement here is a `set`, `create table`, `create function`
-- or `create trigger`, so the pre-deploy census exempts this migration from
-- `pgmigrate.CensusTableLimit` (catalog-only: no row of any existing table is read or rewritten).
-- `create constraint trigger` takes SHARE ROW EXCLUSIVE on `issues` (waits for writers only, never
-- for readers), under a 500ms `lock_timeout` shorter than `deadlock_timeout`, and this migration
-- locks no other existing table: the trigger on `issue_components` is a migration of its own, so no
-- transaction holds the lock of one of the two tables while it waits for the other's. No statement
-- takes ACCESS EXCLUSIVE on `issues`, `asks`, `graph_nodes`, `graph_tuples` or `artifacts`.
--
-- The fill's progress table and row live in migration 20261205103102, after both triggers, both so
-- these migrations stay catalog-only and so the progress row's `pg_current_xact_id()` is strictly
-- after the transactions that committed the triggers.
--
-- Migrations `20261205103100_issue_resolved`, `20261205103101_issue_resolved_components` and
-- `20261205103102_issue_resolved_fill` store what each issue resolves by its parent chain, which
-- every listing otherwise climbs for each row it lists: the repository walk's answer and whether
-- it ran out of depth (`refs.IssueRepoTerms`), the priority walk's answer and the issue it comes
-- from (`refs.IssuePriorityTerms`), and the key of the issue whose component attachment the issue
-- takes (`api`'s `issueComponentsTerms`).
-- `issue_resolved` holds one row for each issue, and keeps out of the row what a reader reads by
-- key: the project's default repository, the owner's mode and reason, and its members.
-- Its `issue_key` references `issues` with `on delete cascade`, so an issue's delete takes its row
-- with it; the table is empty when the migration creates it, so the key validates no row.
-- `20261205103100` creates the table, the function `issue_resolved_recompute`, and two deferred
-- constraint triggers on `issues`: after an insert, which recomputes the new issue alone, and
-- after an update that changes `parent_key`, `project_key`, `priority` or `repo`, which recomputes
-- the issue and every issue up to 32 links below it.
-- `20261205103101` creates the deferred constraint triggers on `issue_components`: after an insert
-- or a delete, and after an update that moves a row to another issue, each recomputing the subtree
-- of the issue the row is of; a write of a row's mode, reason or members moves no owner and fires
-- none, and the issue write keeps to that: it updates an attachment row in place for an edit to
-- `explicit` or `none` (`writeIssueComponents`), so only an edit to or from `inherit`, which adds
-- or removes the row, recomputes the subtree.
-- `issue_resolved_recompute` is the table's one writer, called by the triggers at the commit of
-- the write that fired them and by the boot fill; it climbs each issue's chain with the
-- walks' own rules and their 32-link cap, and writes only the rows it changes.
-- It takes `priority_members_lock`, the advisory transaction lock `priority_members_recompute`
-- takes, before it reads a source row: the two tables' triggers fire on the same writes in orders
-- that differ between transactions, and two locks taken in two orders would let two writers
-- deadlock where one lock cannot.
-- It refuses to run under REPEATABLE READ or SERIALIZABLE, for the reason
-- `priority_members_recompute` refuses.
-- An event append's update of `issues` sets none of the four columns, so it fires none of the
-- table's triggers.
-- Each trigger migration takes `SHARE ROW EXCLUSIVE` on its one table, which waits for that
-- table's writers and for no reader, under a 500 ms `lock_timeout`, and no `ACCESS EXCLUSIVE` lock
-- on any existing table; the two are apart so that no migration holds the lock of one table while
-- it waits for the other's (`TestTheIssueResolvedMigrationsTakeNoAccessExclusiveLockOnReadTables`
-- in `internal/dispatch/store`).
-- `20261205103102` creates `issue_resolved_fill`, the fill's one progress row, with
-- `migration_xid` later than the commits of both trigger migrations.
-- Each census answers `0`.
--
-- The fill, `store.FillIssueResolved`, writes the row of every issue stored before the triggers
-- existed; every process runs it in the background from boot (`api.RunIssueResolvedFill`), with no
-- lease, as the fill of `priority_members` runs: it waits for every write transaction older than
-- `migration_xid`, and each batch is one short transaction that takes `priority_members_lock`,
-- then the progress row `for update`, recomputes the next 500 issues above the cursor
-- (`store.IssueResolvedBatch`), moves the cursor and commits.
-- It logs `dispatch: the issue_resolved fill began`, `dispatch: the issue_resolved fill is
-- filling` every 30 s, `dispatch: the issue_resolved fill finished`, and, where it has to,
-- `dispatch: the issue_resolved fill is waiting for transactions older than the migration` or
-- `dispatch: the issue_resolved fill has nothing to do: every issue stored before this release has
-- its row`.
-- A failed pass is logged at ERROR and runs again about 30 s later; a progress row that is gone
-- stops it for good.
--
-- Once both fills' records read `done`, a listing of the present that names an `advances` key
-- (`GET /api/v1/issues` and `GET /api/v2/issues`, unpaged or paged, pinned or not) sends the
-- resolved text, which takes each row's repository, priority and component owner from
-- `issue_resolved` and climbs no listed row's chain; only the priority filter keeps its own walk
-- from its candidates (`issuePriorityFilterTerms`), as in every text (`listingResolved` in
-- `internal/dispatch/api/issue_queries.go`).
-- Until then it sends what the release before sends: the stored text once `priority_members`' fill
-- is done, which walks each row's chain for its other values, else the walking text; a listing
-- that names no `advances` key, and a listing at a cut (`as_of`), keep the walking texts, since
-- the table holds the present alone.
-- The texts answer the same bytes (`TestAPriorityListAnswersAsTheMergeBaseAnswers`,
-- `TestAPriorityListAnswersAsTheMergeBaseAnswersBeforeTheResolvedFill`,
-- `TestAPriorityListAnswersAlikeWhileTheResolvedFillRuns`).
-- A process reads the record at its first such listing, again at most once a second while it reads
-- not done, and keeps a done answer for its life.
-- `graphcensus.CensusIssueResolved` compares the table with the listing's walks
-- (`refs.IssueChainTerm` and the terms over it) in one repeatable-read transaction: it prints
-- `census: issue_resolved table=N walk=N table_md5=… walk_md5=… only_in_table=N only_in_walk=N`,
-- up to 20 rows of each kind of difference, and then `census: issue_resolved ok` or `census:
-- issue_resolved REFUSED (N difference(s))`.
-- The tests run it; the `census` subcommand does not.
-- A rollback to the release before leaves the table, its function, its triggers and the progress
-- row in place: that release neither reads nor fills the table, its writes still fire the
-- triggers, which keep the rows right, and a fill it cut short resumes from its cursor once this
-- release boots again.

set local lock_timeout = '500ms';

create table issue_resolved (
  issue_key text primary key references issues (key) on delete cascade,
  repo text,
  repo_too_deep boolean not null,
  priority smallint,
  priority_source text,
  component_owner text
);

-- issue_resolved_recompute refreshes the row of each of `p_root_keys` and, when
-- `p_include_descendants` is true, of each issue up to 32 links below them along
-- `issues.parent_key`, from the walks up their chains. A key no issue holds writes nothing.
--
-- It must run under READ COMMITTED and takes priority_members_lock before reading any source row.
-- Both the deferred triggers and the batched boot fill call this function, so one SQL definition
-- defines the rows everywhere. A row it would write unchanged it leaves as it is, so a recompute
-- that moves nothing leaves no dead row behind.
create or replace function issue_resolved_recompute(
  p_root_keys text[],
  p_include_descendants boolean default true
) returns void language plpgsql as $$
declare
  v_isolation text;
  v_targets text[];
begin
  v_isolation := pg_catalog.current_setting('transaction_isolation');
  if v_isolation <> 'read committed' then
    raise exception
      'issue_resolved_recompute requires READ COMMITTED isolation (got %): under a fixed snapshot its reads would miss a concurrent write committed while waiting on the advisory lock',
      v_isolation
      using errcode = 'object_not_in_prerequisite_state';
  end if;

  -- Serialize every writer of issue_resolved and priority_members (both tables' triggers and fill
  -- batches) before any read, so each recompute reads a state strictly after every writer that
  -- held this lock before it.
  perform public.priority_members_lock();

  if p_root_keys is null or cardinality(p_root_keys) = 0 then
    return;
  end if;

  -- The issues whose climb can read what the write changed: each root and each issue up to 32
  -- links below it, the farthest any walk climbs. The depth bounds the descent through a cycle.
  if p_include_descendants then
    with recursive subtree_walk (key, depth) as (
      select i.key, 0
      from public.issues i
      where i.key = any(p_root_keys)
      union all
      select c.key, s.depth + 1
      from subtree_walk s
      join public.issues c on c.parent_key = s.key
      where s.depth < 32
    )
    select array_agg(distinct key) into v_targets from subtree_walk;
  else
    select array_agg(i.key) into v_targets
    from public.issues i
    where i.key = any(p_root_keys);
  end if;

  if v_targets is null or cardinality(v_targets) = 0 then
    return;
  end if;

  -- One climb of every target's chain, refs.IssueChainTerm's: each row an issue of a target's
  -- chain, its depth, and the three flags that say which walk makes it, each its walk's step
  -- carried one link up (refs.IssueParentInProject, issueRowNoRepo, issueRowNoPriority). Each
  -- answer reads the rows its flag keeps, as refs.IssueRepoTermsOn, refs.IssuePriorityTermsOn and
  -- api's issueComponentsTermsOn read them; one row per depth per target, so the nearest owner is
  -- the one of least depth. A row's flags are each the row below's flag and its step, and repo_open
  -- implies in_project, so a parent can hold a flag only where its child is in_project or is
  -- priority_open with no priority of its own: the climb stops above any other row, whose parents
  -- would hold no flag and so feed no answer. refs.IssueChainTerm climbs on, since the listing's
  -- `advances` read every issue above.
  with recursive resolved_chain (start, key, parent_key, project_key, priority, repo, in_project, repo_open, priority_open, depth) as (
    select i.key, i.key, i.parent_key, i.project_key, i.priority, i.repo, true, true, true, 0
    from public.issues i
    where i.key = any(v_targets)
    union all
    select c.start, p.key, p.parent_key, c.project_key, p.priority, p.repo,
           c.in_project and p.project_key = c.project_key,
           c.repo_open and c.repo is null and p.project_key = c.project_key,
           c.priority_open and c.priority is null,
           c.depth + 1
    from resolved_chain c
    join public.issues p on p.key = c.parent_key
    where c.depth < 32 and (c.in_project or (c.priority_open and c.priority is null))
  ),
  owners as (
    select distinct on (c.start) c.start, c.key as owner_key
    from resolved_chain c
    join public.issue_components ic on ic.issue_key = c.key
    where c.in_project
    order by c.start, c.depth
  ),
  resolved as (
    select c.start,
           max(c.repo) filter (where c.repo_open) as repo,
           coalesce(bool_or(c.depth = 32 and c.repo is null and c.parent_key is not null) filter (where c.repo_open), false) as repo_too_deep,
           max(c.priority) filter (where c.priority_open and c.priority is not null) as priority,
           max(c.key) filter (where c.priority_open and c.priority is not null and c.depth > 0) as priority_source
    from resolved_chain c
    group by c.start
  )
  insert into public.issue_resolved (issue_key, repo, repo_too_deep, priority, priority_source, component_owner)
  select r.start, r.repo, r.repo_too_deep, r.priority, r.priority_source, o.owner_key
  from resolved r
  left join owners o on o.start = r.start
  on conflict (issue_key) do update set
    repo = excluded.repo,
    repo_too_deep = excluded.repo_too_deep,
    priority = excluded.priority,
    priority_source = excluded.priority_source,
    component_owner = excluded.component_owner
  where (issue_resolved.repo, issue_resolved.repo_too_deep, issue_resolved.priority,
         issue_resolved.priority_source, issue_resolved.component_owner)
        is distinct from
        (excluded.repo, excluded.repo_too_deep, excluded.priority,
         excluded.priority_source, excluded.component_owner);
end $$;

-- issues_issue_resolved recomputes the written issue alone after an insert, since every issue a
-- transaction inserts is recomputed at its commit by its own row's trigger and an issue moved under
-- a new one fires the update trigger, and the issue and its subtree after an update.
create or replace function issues_issue_resolved() returns trigger language plpgsql as $$
begin
  perform public.issue_resolved_recompute(array[new.key], tg_op = 'UPDATE');
  return null;
end $$;

create constraint trigger issues_issue_resolved_insert
  after insert on issues
  deferrable initially deferred
  for each row
  execute function issues_issue_resolved();

create constraint trigger issues_issue_resolved_update
  after update of parent_key, project_key, priority, repo on issues
  deferrable initially deferred
  for each row
  when (old.parent_key is distinct from new.parent_key
     or old.project_key is distinct from new.project_key
     or old.priority is distinct from new.priority
     or old.repo is distinct from new.repo)
  execute function issues_issue_resolved();
