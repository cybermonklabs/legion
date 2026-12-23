-- replaces: 20261201141645_project_rank_order.up.sql sha256:e6e1a26ac93bdeafa039993682b63dc4a0d333b7fd31483993889b404dd90bcd
-- replaces: 20261201141645_project_rank_order.up.sql sha256:e89b84736ecab408e345955ecfea4a81eae6649357cabeda5c2833daadfef5f0
-- 20261201141645_project_rank_order.up.sql: the project's delivery-rank setting, keyed by the
-- project's key. priority_first uses an issue's resolved priority, then its board rank;
-- board_rank_alone uses only its board rank. rank_order is nullable, with a null default: each
-- project that a create route of this release makes (POST /api/v1/projects, POST /api/v2/projects)
-- gets its row in the create's transaction, naming only project_key, so the row holds null. A
-- project created before this release, or by an older process while this release rolls, has no
-- row. In this release a null and a missing row both read priority_first, and no route writes a
-- setting value. Since the delivery-rank cutover, Dispatch ranks by no setting: only the cutover
-- (api.DeliveryRankCutover) reads the column (deliveryrank.Settings).
--
-- The first text of this version, which the first replaces line above names, added
-- projects.rank_order.
-- That alter takes ACCESS EXCLUSIVE on projects, which waits behind every read of the release that
-- still serves while this one rolls, and holds every later read and write of projects behind it
-- while it waits. Production never ran it. A database that did (a test, staging or development
-- database) keeps its recorded row of this version, which that replaces line accepts, so this text
-- never runs there: it gets this table, and each value the old column holds, from 20261206233626.
--
-- The table has no foreign key to projects: creating one takes SHARE ROW EXCLUSIVE on projects,
-- which waits on its writers. The table's reads are a project create's check for a row under its
-- new key (api/projects.go) and the delivery-rank cutover's own: its check
-- (api.deliveryRankCutoverMade) asks whether the column's default is one_board_order, whether any
-- row holds a value other than one_board_order or none, and whether each project has a row under
-- its key. A new table holds no row, so nothing existing is refused or rewritten, and no lock is
-- taken on projects. This migration writes no row for a project that exists already.
create table project_rank_orders (
  project_key text primary key,
  rank_order text check (rank_order in ('priority_first', 'board_rank_alone'))
);
