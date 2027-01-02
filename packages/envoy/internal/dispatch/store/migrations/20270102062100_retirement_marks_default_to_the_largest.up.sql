-- 20270102062100_retirement_marks_default_to_the_largest.up.sql
--
-- artifact_retirements.updates_through and versions_through say up to which stored edit and version a document was
-- retired. A build that reads them takes a retired document for a standing one once it has a later edit or version.
-- A build that no longer writes them leaves them to their default. With a default of 0, each document that it retires
-- would stand again for the earlier build that serves beside it, so the default is now the largest number that the
-- columns hold. No row changes: each row keeps the numbers that its retirement wrote.
--
-- Setting a default rewrites no row and holds ACCESS EXCLUSIVE on this small table only for the change of the catalog.
alter table artifact_retirements
    alter column updates_through set default 9223372036854775807,
    alter column versions_through set default 9223372036854775807;
