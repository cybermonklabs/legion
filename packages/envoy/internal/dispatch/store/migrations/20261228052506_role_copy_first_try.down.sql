-- 20261228052506_role_copy_first_try.down.sql
--
-- The rollback an operator runs by hand, once the image is rolled back past the release that carries
-- 20261228052506: the release before it reads none of these columns. The first tries that it drops are
-- lost, so the next release that carries the migration says of each open copy that the time of its
-- first try is not known.
alter table outbox_role_copy_expiries
    drop column first_tried_at,
    drop column last_try_reason,
    drop column first_try_unknown;

alter table event_recipients
    drop column first_tried_at,
    drop column last_try_reason,
    drop column first_try_unknown;

delete from schema_migrations where version = 20261228052506;
