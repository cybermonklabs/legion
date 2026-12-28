-- 20261227215723_issues_handover_facts.down.sql
--
-- The rollback an operator runs by hand, in one transaction (psql --single-transaction), with no
-- process of the release that carries 20261227215723 serving. The release before reads and
-- writes neither of its tables and keeps the facts through the trigger, so rolling back past
-- 20261227215723 is an image rollback alone; this file is for a schema rolled back too.
--
-- It drops the trigger, its functions, the facts' table and the fill's progress table, and deletes
-- the migration's version row, so the next boot of a release that carries it adds them again and
-- fills them again: no fact kept before the rollback, and gone stale while no trigger kept it, is
-- served.
drop trigger issue_handover_facts on events;
drop function issue_handover_facts();
drop function issue_payload_carries_legion(jsonb);
drop table issue_handover_facts_fill;
drop table issue_handover_facts;
delete from schema_migrations where version = 20261227215723;
