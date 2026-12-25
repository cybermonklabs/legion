-- The rollback an operator runs by hand, with no process of this release serving. The previous
-- release reads no repository_id. It drops the column and deletes the migration's version row, so
-- the next boot of a release that carries it applies it again. It is one statement, so the drop and
-- the delete are one transaction however it is run.

do $$
begin
	alter table pull_request_heads drop column repository_id;
	delete from schema_migrations where version = 20261224210000;
end $$;
