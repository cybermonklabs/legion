-- 20261229120002_kept_delivery_expiries_final_reason.down.sql
--
-- An operator runs this by hand, once no process serves a build that uses the column.
alter table kept_delivery_expiries drop column final_reason;

delete from schema_migrations where version = 20261229120002;
