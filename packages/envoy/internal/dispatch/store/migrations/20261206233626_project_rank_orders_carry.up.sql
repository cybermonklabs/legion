-- 20261206233626_project_rank_orders_carry.up.sql: project_rank_orders, and the settings of
-- projects.rank_order carried into it, for a database that ran the first text of 20261201141645
-- (a test, staging or development database; production never ran it). There that version is
-- recorded, and its replaces line accepts the row, so its new text never runs: the table is
-- missing, and every setting stored before this migration runs is in the old column. No route
-- writes the old column: a project create writes the project's row into project_rank_orders,
-- naming only project_key, so the row holds the column's default: null until the delivery-rank
-- cutover (api.DeliveryRankCutover) makes the default one_board_order. This release read a null
-- as priority_first; Dispatch now ranks by none of these values (deliveryrank.Settings). So a
-- value the old column takes while this release rolls is one written by hand, and no build of
-- this release reads it.
--
-- The table is 20261201141645's, byte for byte apart from `if not exists`, so on every other
-- database, production and a new one, where 20261201141645 created it, the create does nothing.
--
-- The copy is one inline statement. It names no rank_order column of projects, which a new
-- database and production do not have, so it reads the old column, where one exists, through the
-- row as jsonb (to_jsonb(p)). Its gate asks one row of projects whether it has that key, in a
-- scalar subquery that names no column of the outer row, so Postgres plans it once, as an
-- InitPlan, and makes it the One-Time Filter of a Result node above the scan of projects. Where
-- projects has no rank_order column the gate is false and the scan of projects is never executed:
-- the statement reads one row of projects. Where projects is empty the gate is null and nothing is
-- inserted, which is right: there is no setting to copy. It copies each value the old column
-- holds and skips each null: a project with no value gets no row here, which this release read as
-- priority_first, as it read a null; the delivery-rank cutover later inserts a row holding
-- one_board_order for each project that has none. Measured with EXPLAIN ANALYZE on
-- PostgreSQL 18.7, over 200 rows without the column:
-- "One-Time Filter: (InitPlan 1).col1" and "Seq Scan on projects p (never executed)"; with the
-- column and 80 of the 200 rows set, "Tuples Inserted: 80".
--
-- The statement reads projects with a reader's ACCESS SHARE only, which waits on no read or write
-- of the release that still serves, and writes only the new table; a row the table already holds
-- is kept (`on conflict do nothing`).
--
-- The old column stays: no build of this release reads or writes it, and dropping it would take
-- ACCESS EXCLUSIVE on projects.
-- replaces: 20261206233626_project_rank_orders_carry.up.sql sha256:2158f67adcc9834bae7a1d3bb68bdddf7a623dac68f8583e3f0c44f7d80b7b04
-- replaces: 20261206233626_project_rank_orders_carry.up.sql sha256:9f960868d19e786c5a939983ac5e9d10c01d855b8096d28dd9f097ce12c8d123
create table if not exists project_rank_orders (
  project_key text primary key,
  rank_order text check (rank_order in ('priority_first', 'board_rank_alone'))
);

insert into project_rank_orders (project_key, rank_order)
select p.key, to_jsonb(p)->>'rank_order'
from projects p
where (select to_jsonb(x) ? 'rank_order' from projects x limit 1)
  and to_jsonb(p)->>'rank_order' is not null
on conflict (project_key) do nothing;
