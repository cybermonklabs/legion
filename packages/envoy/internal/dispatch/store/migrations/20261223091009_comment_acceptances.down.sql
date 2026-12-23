-- The rollback an operator runs by hand, once no build of this release serves and after the
-- rollback of the mirror's functions (20261223091100), since the take and the mirror write the
-- table: it drops the record of the comments a session took.
drop table comment_acceptances;
