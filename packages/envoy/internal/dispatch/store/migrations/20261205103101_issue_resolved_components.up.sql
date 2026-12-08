-- replaces: 20261205103101_issue_resolved_components.up.sql sha256:70fee2fefc35862a7cc48fd1ac2dc677d2b1182945a8be94f6204a4b076eaa23
-- 20261205103101_issue_resolved_components.up.sql — the deferred constraint triggers on
-- `issue_components` that keep 20261205103100's `issue_resolved` equal to its component owners.
--
-- An issue's component owner is the nearest issue of its own project on its chain, itself first,
-- that holds an `issue_components` row, so a row inserted or deleted, or moved to another issue,
-- can move the owner of the issue it is of and of every issue up to 32 links below it. Each
-- trigger recomputes that subtree through `issue_resolved_recompute`, the table's one writer, at
-- the commit of the writer's transaction and under the lock every writer of the table takes
-- (20261205103100 says why it is deferred and locked). A write of a row's `mode` or `reason`, or of
-- its members (`issue_component_members`), moves no owner: a reader reads those by the owner's key,
-- so no trigger follows them. The writer keeps to that too: api's writeIssueComponents updates the
-- row in place for an edit to `explicit` or `none` (an upsert on `issue_key`), so only an edit that
-- adds the issue's row or takes it away, to or from `inherit`, recomputes the subtree.
--
-- Locks and pre-deploy census: every statement here is a `set`, `create function` or
-- `create trigger`, so the pre-deploy census exempts this migration from
-- `pgmigrate.CensusTableLimit` (catalog-only: no row of any existing table is read or rewritten).
-- `create constraint trigger` takes SHARE ROW EXCLUSIVE on `issue_components` (waits for writers
-- only, never for readers), under a 500ms `lock_timeout` shorter than `deadlock_timeout`, and this
-- migration locks no other existing table. It is a migration of its own, apart from the triggers
-- on `issues`, so that no transaction holds the lock of one of the two tables while it waits for
-- the other's, behind a writer that writes them in the other order and waits on it. Between the
-- two migrations a write of `issue_components` fires no trigger, so the fill (20261205103102) waits
-- for every transaction older than its progress row, which this migration's commit precedes.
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

create or replace function issue_components_issue_resolved() returns trigger language plpgsql as $$
begin
  if tg_op = 'INSERT' then
    perform public.issue_resolved_recompute(array[new.issue_key], true);
  elsif tg_op = 'DELETE' then
    perform public.issue_resolved_recompute(array[old.issue_key], true);
  else
    perform public.issue_resolved_recompute(array[old.issue_key, new.issue_key], true);
  end if;
  return null;
end $$;

create constraint trigger issue_components_issue_resolved
  after insert or delete on issue_components
  deferrable initially deferred
  for each row
  execute function issue_components_issue_resolved();

create constraint trigger issue_components_issue_resolved_moved
  after update of issue_key on issue_components
  deferrable initially deferred
  for each row
  when (old.issue_key is distinct from new.issue_key)
  execute function issue_components_issue_resolved();
