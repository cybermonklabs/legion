-- 20261129085727 adds one nullable column with no default to events and writes no row: every
-- stored row reads null in it, an event no keyed write appended. Nothing is refused or rewritten.
select 0;
