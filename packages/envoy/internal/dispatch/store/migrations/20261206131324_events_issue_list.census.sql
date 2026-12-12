-- 20261206131324 adds a nullable column with no default to events and writes no row: every
-- stored row reads null in it, which every reader answers as an event with no issue_list.
-- Nothing is refused or rewritten.
select 0;
