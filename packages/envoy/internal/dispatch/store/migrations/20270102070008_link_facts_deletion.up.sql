-- 20270102070008_link_facts_deletion.up.sql: a job of the server deletes the facts of graph_tuples that repeat a link.
--
-- The facts are too many for a migration. The job reads and writes the row that this file adds: how far it is, how many
-- facts it deleted, and copied_at once none is left. No trigger lets such a fact in any more (link_facts_closed).
--
-- The facts are about a fifth of the table. At PostgreSQL's default of 20% dead rows, a vacuum could stay out after the
-- deletion, so the table asks for one at 5%.
--
-- The release before reads neither the row nor the setting, so a rollback is an image rollback, and the deletion goes on
-- with the next start of this release.
set local lock_timeout = '500ms';

alter table public.graph_tuples set (autovacuum_vacuum_scale_factor = 0.05);
insert into public.table_copies (copy) values ('link_facts_deletion');
