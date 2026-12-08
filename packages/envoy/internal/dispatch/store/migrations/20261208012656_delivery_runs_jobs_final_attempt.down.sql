-- The rollback an operator runs by hand, with no process of this release serving. The previous
-- release reads none of what this drops. This loses the proof of each stored final listing.
-- The installed trigger function can remain: after the drop, the ignored jobs_final_attempt and
-- jobs_final_digest keys occur in no row. Retaining the function also avoids overwriting a later
-- migration's replacement.
-- It drops both proof columns and deletes the migration's version row, so the next boot of a
-- release that carries it applies it again. It is one statement, so the drop and the delete are
-- one transaction however it is run: run by psql with autocommit, a failure of the delete leaves
-- both columns and the version row as they were.

do $$
begin
	alter table delivery_runs drop column jobs_final_attempt, drop column jobs_final_digest;
	delete from schema_migrations where version = 20261208012656;
end $$;
