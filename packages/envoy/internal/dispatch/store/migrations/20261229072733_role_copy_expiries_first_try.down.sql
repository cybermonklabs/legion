-- 20261229072733_role_copy_expiries_first_try.down.sql
--
-- The rollback an operator runs by hand, once the image is rolled back past the release that carries
-- 20261229072733: the release before it reads none of these columns. The first tries that it drops are
-- lost, so the next release that carries the migration says of each open copy that the time of its
-- first try is not known.
alter table outbox_role_copy_expiries
    drop column first_tried_at,
    drop column last_try_reason,
    drop column first_try_unknown,
    drop column open_try_at;

delete from schema_migrations where version = 20261229072733;
