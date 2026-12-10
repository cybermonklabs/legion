-- 20261210120003_issue_resolved_values_fill.up.sql — the single progress row of the boot fill of
-- the copies 20261210120000 adds to issue_resolved (store.FillIssueResolvedValues, writer 4).
--
-- 20261210120001's and 20261210120002's triggers keep the copies of every write after them; this
-- row's fill writes the copies of the rows stored before, in committed keyset batches of issues,
-- each holding the priority_members key exclusive. Its last batch writes every row whose copies are
-- still owed (issue_resolved_values_owed) and records the row done only where none is left and the
-- fill of issue_resolved (20261205103102) reads done, so no row the latter inserts later can
-- lack its copies. The priority orders and the grouped last-update orders of GET /api/v2/issues walk
-- the copies' indexes only where this row reads done, read in the statement that reads the page
-- (api's issueResolvedValuesFilled), and sort the filtered rows until then.
--
-- `migration_xid` records pg_current_xact_id() of this migration, which runs strictly after the
-- column and trigger migrations committed, so a write that missed a trigger took its transaction id
-- before then; the fill waits until pg_snapshot_xmin(pg_current_snapshot()) > migration_xid before
-- its first batch (CursorFill). `cursor` is the last issues.key the fill wrote in keyset order.
--
-- The row is done from the start where issues holds no row at this migration: the triggers'
-- create trigger statements took SHARE ROW EXCLUSIVE on issues and on issue_last_event, waiting for
-- every transaction that wrote either before they committed, so every issue and every row of
-- issue_last_event is either committed before them, and visible to this check, or written under
-- them, and an empty issues table (a fresh test database, the seeder, a loader) owes no copy.
--
-- It is a migration of its own after the trigger migrations, for the reason above and so that each
-- of them holds catalog statements alone. The existence check reads at most one row of issues
-- under ACCESS SHARE, so this migration locks no existing table above ACCESS SHARE and writes
-- issue_resolved_values_fill alone.
create table issue_resolved_values_fill (
  singleton boolean primary key default true check (singleton),
  cursor text not null default '',
  migration_xid xid8 not null,
  done boolean not null default false,
  completed_at timestamptz
);

insert into issue_resolved_values_fill (migration_xid, done, completed_at)
select pg_current_xact_id(), empty, case when empty then now() end
from (select not exists (select from public.issues) as empty) issues_held;
