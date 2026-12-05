-- 20261202203342_search_items_fill_guard.up.sql — stops the boot while the search items fill is not
-- complete, so that 20261202203343 builds search_items_search on the filled table and on no other.
--
-- 20261201082431's header says why the indexes of search_items are built on the filled table, and
-- that the release that builds them reads the fill's done first: this is that read. A database
-- that held a searchable item when 20261201082431 applied records the fill not done, and the server
-- of that release fills the table in the background (store.FillSearchItems) and records done when
-- it has. A deployment that skips that release, or stops it before its fill finishes, reaches this
-- migration with the table not filled.
--
-- One select of the fill's one row. Where done is true it selects no row, and the migration is
-- recorded. Where done is false it casts a text to an integer, which Postgres refuses (22P02) with
-- that text in its message: the text names search_items_fill and the way out. The migration rolls
-- back, the runner stops at the first migration that fails (store.migrateThrough), so neither this
-- version nor 20261202203343 is recorded and no index is built, and the boot fails with that line.
-- The way out is the release that holds 20261201082432 and not this migration: boot it, wait until
-- its log says `dispatch: the search items fill finished` (search_items_fill reads done), then boot
-- this release again.
--
-- The text ends with the fill's cursor, read from the row: a text made of constants alone is one
-- Postgres folds while it plans the statement, and its cast would then fail on every database,
-- done or not.
--
-- It is a plain select, with no `into`, no DO block and no call of a function: a DO block, or a
-- statement that names a relation of pg_catalog, takes the census's table-size exemption and its
-- concurrent index exception from every later migration pending in the same deploy (pgmigrate's
-- takesLaterExemptions and listedKind), 20261202203343's among them. And it is a migration of its
-- own because 20261202203343 runs outside a transaction, where the runner admits one statement,
-- the concurrent build (pgmigrate's concurrentIndex).
--
-- It reads one row under ACCESS SHARE, locks nothing above it, and writes nothing. Its census
-- answers 1 where the fill is not done, so the pre-deploy census stops the deploy before a pod is
-- replaced.
select ('dispatch: search_items_fill reads not done, and this release builds the search index of search_items on the filled table alone. '
        'Boot a build that holds migration 20261201082432_search_items_queue and not 20261202203342_search_items_fill_guard, '
        'wait until its log says "dispatch: the search items fill finished" (select done from search_items_fill reads true), '
        'then boot this build. The fill is at kind ''' || f.kind || ''', id ''' || f.id || '''.')::integer
  from search_items_fill f
 where not f.done;
