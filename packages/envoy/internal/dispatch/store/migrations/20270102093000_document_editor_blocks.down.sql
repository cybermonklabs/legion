-- Drops the sums of the blocks that the editor's code wrote. A build that writes documents with that
-- code then fails each write of a version with a large block, so run this only once no process serves
-- such a build. The next boot of a release with 20270102093000 makes the table again, empty, so this
-- file deletes that row.
drop table document_editor_blocks;
delete from schema_migrations where version = 20270102093000;
