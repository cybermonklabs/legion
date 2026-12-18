-- 20261203094524 creates issue_last_event, which is new and holds no row, its two indexes and its
-- foreign key to issues: it reads no existing row, refuses none and rewrites none. The boot fill
-- (store.FillIssueLastEventIDs) writes the rows of the events already stored, outside every
-- migration.
select 0;
