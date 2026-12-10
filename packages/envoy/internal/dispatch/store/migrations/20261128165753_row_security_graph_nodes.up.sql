-- 20261128165753_row_security_graph_nodes.up.sql — row security on graph_nodes (class G, store.RowSecurityGraphNodes).
--
-- Class G: a graph node passes dispatch_node_visible over its own row, the rule of its kind (the
-- owner-run function names each kind's rule), so the policy reads no other table under row
-- security.
--
-- graph_nodes gets row security, not forced, and one policy named viewer, for all commands and to
-- public, whose USING and WITH CHECK are the same three arms: the statement does not run as the
-- request role (dispatch_request_role), or the viewer is open while no project is private (the R5
-- fast path), or the class's predicate. Only dispatch_app meets the predicate. The table's owner
-- bypasses row security, which is not forced, so the migrations, the system pool and the release
-- before this one, which run as the owner, read and write every row as before, and every other
-- role (the read login) passes the first arm. The first two arms each read only the settings and
-- are read once per statement. A policy names no role, so it is made before dispatch_app exists
-- (the last migration of this release makes it). store.RowSecurityClasses names the table's class
-- and reason, and store.TestEveryTableIsClassedForRowSecurity holds it to the catalog.
--
-- ENABLE ROW LEVEL SECURITY and CREATE POLICY change the catalog alone: each takes ACCESS
-- EXCLUSIVE on graph_nodes for the moment it runs, bounded by the lock_timeout set below and tried
-- again as every lock wait is, and reads no row, so the census admits the migration at any table
-- size (pgmigrate's catalog-only kinds). The table has a migration of its own because each of
-- these migrations takes at most one lock of SHARE or stronger (plan v140, rd-merge condition 10):
-- the migration holds no table while it waits for another, so no request can close a lock cycle
-- with it. No row is read, rewritten or refused, and the census answers 0. Rollback is an image
-- rollback: the release before this one runs as the owner and meets no policy.

-- The smallest whole second at which one attempt at this lock was granted in at least 90% of the
-- times of each sample of the production database's locks (90.2% and 90.2%); the lock test's
-- heldTableWaits gives the samples and their waits.
set local lock_timeout = '23s';

alter table public.graph_nodes enable row level security;
create policy viewer on public.graph_nodes for all to public
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_node_visible(graph_nodes.kind, graph_nodes.id, graph_nodes.project_key, graph_nodes.parties))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_node_visible(graph_nodes.kind, graph_nodes.id, graph_nodes.project_key, graph_nodes.parties));
