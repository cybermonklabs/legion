-- The rollback an operator runs by hand, once no build of this release serves and after the
-- rollback of the bridge (20261230200104), since the take and the bridge write the table: it drops
-- the record of the comments a session took.
drop table comment_acceptances;
