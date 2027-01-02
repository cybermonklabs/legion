-- 20270102040004_route_roster_unreadable_roles.down.sql
--
-- An operator runs this by hand, once no process serves a build that uses the columns.
alter table route_roster
    drop column unreadable_roles,
    drop column unreadable_sent_at;

delete from schema_migrations where version = 20270102040004;
