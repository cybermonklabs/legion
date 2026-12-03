-- 20261203094524 adds one nullable column, last_event_id bigint, to issues with no default and no
-- check, and fills no row: every existing row reads null, so it refuses and rewrites no row.
select 0;
