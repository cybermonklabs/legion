-- The rollback an operator runs by hand, once no build of this release serves and after the
-- rollback of the bridge (20261230200104), since the take and the bridge write the table: it drops
-- the record of the comments a session took.
-- It also deletes the version row of 20261230200120, which lets dispatch_reader read the table, so
-- the next upgrade grants that again.
drop table comment_acceptances;
delete from public.schema_migrations where version in (20261230200004, 20261230200120);
