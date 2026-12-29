-- 20261229120000_role_epochs.down.sql
--
-- An operator runs this by hand, once no process serves a build that uses the table or the column. It
-- deletes the epochs: a later build then takes the first effect of a role under any epoch.
alter table comment_deliveries drop column holder_epoch;

drop table role_epochs;

delete from schema_migrations where version = 20261229120000;
