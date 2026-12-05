-- 20261129162825_eval_project_deleted.up.sql
--
-- A deleted project leaves no eval row behind (dispatch://INFRA-6238/spec, R4; the ruling
-- dispatch://INFRA-6238/comment/1dd443e1-d0ba-4244-a3e0-ca5859977f22). An eval's id is
-- `<project key>/<slug>`, so a project made again under a deleted project's key would read every
-- eval row the deleted one left. From this migration on, the delete of a project's row in
-- projects removes, in its own transaction, each row of the project from every table named eval_*
-- that carries a project_key or an eval_id of `<key>/<slug>`, and keeps every row of every other
-- project, one whose key begins with the deleted key among them (EVTX's rows stay when EVT goes).
--
-- Before it, the delete removed the project's rows from ten of the twenty-one such tables:
--   - eval_versions, eval_days_defaults, eval_range_figures, eval_day_figures, eval_figures_built
--     and eval_figure_cuts_stale cascade, their project_key referencing projects on delete cascade
--     (20261117100005, 20261117100006, 20261120072042).
--   - eval_days, eval_day_members and eval_days_owed lose them to the trigger
--     eval_days_project_deleted (20261117100006).
--   - eval_rebuild_moved loses them to its own trigger, eval_rebuild_moved_project_deleted
--     (20261120072042).
-- Twelve of the twenty-one hold no foreign key to projects and lose no row to
-- eval_days_project_deleted: eval_rebuild_moved, and eleven whose rows nothing deleted:
--   - eval_series and eval_readings (20261117100005) carry an eval_id and no project_key.
--   - eval_days_walks, eval_days_serving, eval_rebuild_walks, eval_rebuild_firsts,
--     eval_rebuild_days, eval_rebuild_members, eval_rebuild_range_figures, eval_rebuild_day_figures
--     and eval_rebuild_reverify (20261117100021) carry a project_key with no foreign key: seven of
--     the eight tables named eval_rebuild_, eval_rebuild_moved being the eighth.
-- The trigger eval_project_deleted below deletes the deleted project's rows of those eleven.
--
-- A trigger, and no foreign key with on delete cascade, for each of the eleven:
--   - eval_series and eval_readings have no column that a foreign key to projects could name: the
--     project is the first part of the eval id, and a project_key column to reference would be a
--     new column for every reader and writer to fill, and a write of every stored row.
--   - eval_days_walks, eval_days_serving and eval_rebuild_walks hold the delivery walk's rows under
--     project_key '', which names no project and which a foreign key would refuse.
--   - eval_rebuild_firsts, eval_rebuild_days, eval_rebuild_members and eval_rebuild_reverify stage
--     and queue the day rows and members of eval_days and eval_day_members, whose project_key can
--     be an owner key (':' || repo || …, 20261117100006) that names no project, which is why those
--     two tables hold no foreign key either.
--   - eval_rebuild_range_figures and eval_rebuild_day_figures stage the figures of projects alone,
--     so a foreign key could hold them; their write path decides them. A foreign key checks every
--     insert and every update of the key, a probe of projects and a FOR KEY SHARE lock on the
--     project's row each, and a rebuild stages these rows in bulk under the refresher's lease, in
--     the passes the bench holds to timed budgets (evals/evalbench); the trigger adds nothing to
--     any write of the eleven, and costs one delete per table when a project is deleted.
-- What the trigger gives up: a foreign key would refuse a row of the project that a writer which
-- read the project before its delete committed sends after it, and the trigger does not, so such
-- a row is left, as eval_days_project_deleted has left such a row of eval_days since
-- 20261117100006.
--
-- The trigger matches the key whole. A row of eval_series or eval_readings is the project's when
-- split_part(eval_id, '/', 1) = old.key: no project key holds a '/' (projects' check,
-- ^[A-Z][A-Z0-9]{1,9}$, 0001_init), so the part before the first '/' is the whole key, and EVTX/…
-- is never EVT's, which a prefix match (eval_id like 'EVT%') would take. eval_readings_changed and
-- eval_series_changed read an eval's project the same way (20261117100012, 20261117100013). A row
-- of the other nine is the project's when project_key = old.key.
--
-- The index each delete reads:
--   - eval_series_project and eval_readings_project, added below on (split_part(eval_id, '/', 1)):
--     the expression the delete compares, so the delete reads the project's rows alone. The one
--     index of eval_series that leads with eval_id, its primary key, orders it in the database's
--     collation, where the rows of a prefix are no range of keys, and eval_readings_row holds only
--     the readings no correction replaced. No read of this tree names the expression, so neither
--     index moves a read's plan. Each costs one index entry per row inserted: the series the seed
--     and a register write store, a few per eval and version, and the readings the readings write
--     stores, none of them among the rows a walk or a rebuild writes in bulk.
--   - the primary key of each of the seven eval_rebuild_ tables it deletes from, which leads with
--     rebuild_id: the delete names the ids of eval_rebuilds (rebuild_id = any(rebuilds)), one probe
--     per row of eval_rebuilds, as the refresher's cleanRebuilds names them (evals/rebuild.go). A
--     rebuild, and a staging of first paints, stages every row under the id of its eval_rebuilds
--     row, and that row outlives the rows staged under it: cleanRebuilds deletes a staging's row
--     (state staged) only once it has deleted the staging's staged rows, and keeps a rebuild's;
--     the bench's reset deletes every row of those tables as well as of eval_rebuilds
--     (evals/evalbench). The key's second column is project_key in eval_rebuild_days,
--     eval_rebuild_members, eval_rebuild_range_figures, eval_rebuild_day_figures and
--     eval_rebuild_reverify, so each probe reads the project's rows alone; in eval_rebuild_walks
--     and eval_rebuild_firsts the family stands between them, so a probe reads the project's rows
--     within each family of the rebuild.
--   - the primary key (family, project_key) of eval_days_walks and eval_days_serving, by its
--     second column (a skip scan over their five families at most, which Postgres 18 can make).
--     Each holds one row per family and project, a few pages, which Postgres may read whole
--     instead.
--
-- Order and locks. The trigger runs in the delete's transaction, after the delete has locked the
-- project's row: Postgres fires a table's AFTER ROW triggers of one event in the order of their
-- names, the foreign keys' own (RI_ConstraintTrigger_…) before every lower-case name, so the
-- foreign keys' cascades fire first, then eval_days_project_deleted, eval_project_deleted and
-- eval_rebuild_moved_project_deleted. So the days that the deletes of eval_days_project_deleted
-- queue into eval_rebuild_reverify under the project's key while a rebuild is building
-- (eval_rebuild_queue_days and eval_rebuild_queue_members, through the project's Legion walk and
-- the delivery walk, whose project_key is '') go with the project's other queued days, and the
-- rows those deletes record in eval_rebuild_moved (eval_rebuild_record_moved) go with
-- eval_rebuild_moved_project_deleted, which fires after this trigger; this trigger writes no row
-- of eval_days, so it records none there. It deletes the registry's rows, then the walk and
-- serving records in the order a page of the refresher writes them (evals' recordWalkIn:
-- eval_days_walks, then eval_days_serving), then the staged rows in the order cleanRebuilds
-- deletes them, so the trigger and those two writers take those tables in one order.
-- A rebuild's flip (evals' flipRebuild) takes the walk and serving records in the other order: it
-- upserts eval_days_serving before eval_days_walks.
-- Each delete takes ROW EXCLUSIVE on its table, which no write waits on, and locks the rows it
-- deletes, all of them the project's: it locks no row of another project and nothing of projects
-- beyond the delete's own lock. A writer that holds a row of the project and then waits on the
-- project's row (a foreign key's check of eval_days_defaults or of the figure tables), while the
-- delete waits on that writer's row, deadlocks with it, and Postgres fails one of the two
-- transactions; the cascades and eval_days_project_deleted could meet the same before this
-- trigger. So does a flip that has upserted the project's serving record and then waits on its walk
-- record, which the trigger has deleted, while the trigger waits on that serving record: Postgres
-- fails one of the two, and the deadlock is accepted as the others are.
--
-- It adds no foreign key, so it checks no stored row, and it deletes none: nothing in this tree
-- deletes a project but its tests (the ruling: nothing on main deletes a project), so no
-- deployed database holds a row of a deleted project in the eleven tables.
--
-- Two indexes, a function and a trigger on projects: the index builds read their tables' rows and
-- nothing rewrites one, and the release before this one reads and writes what it did, so the two
-- builds roll together (cmd/dispatch/README.md, "Database migrations"). Each index build holds
-- SHARE on its table, eval_series or eval_readings, until this transaction commits, which a write
-- of that table waits on; the census sizes both and refuses either above its table limit. The
-- trigger takes SHARE ROW EXCLUSIVE on projects for the length of this transaction, which holds a
-- project write and no project read, as 20261117100006's did. The census answers 0, and rolling
-- back past it is an image rollback alone.
create index eval_series_project on eval_series (split_part(eval_id, '/', 1));
create index eval_readings_project on eval_readings (split_part(eval_id, '/', 1));

create function eval_project_deleted() returns trigger language plpgsql as $$
declare
  rebuilds constant bigint[] := array(select id from eval_rebuilds);
begin
  delete from eval_series where split_part(eval_id, '/', 1) = old.key;
  delete from eval_readings where split_part(eval_id, '/', 1) = old.key;
  delete from eval_days_walks where project_key = old.key;
  delete from eval_days_serving where project_key = old.key;
  delete from eval_rebuild_days where rebuild_id = any(rebuilds) and project_key = old.key;
  delete from eval_rebuild_members where rebuild_id = any(rebuilds) and project_key = old.key;
  delete from eval_rebuild_range_figures where rebuild_id = any(rebuilds) and project_key = old.key;
  delete from eval_rebuild_day_figures where rebuild_id = any(rebuilds) and project_key = old.key;
  delete from eval_rebuild_firsts where rebuild_id = any(rebuilds) and project_key = old.key;
  delete from eval_rebuild_reverify where rebuild_id = any(rebuilds) and project_key = old.key;
  delete from eval_rebuild_walks where rebuild_id = any(rebuilds) and project_key = old.key;
  return null;
end $$;

create trigger eval_project_deleted after delete on projects
  for each row execute function eval_project_deleted();
