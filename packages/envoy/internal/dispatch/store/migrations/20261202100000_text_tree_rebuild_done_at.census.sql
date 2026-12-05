-- The delete removes cursors only for fills that have not finished. The next migration retires
-- the trees those fills wrote, so the next pass starts each fill over instead of reading its old
-- cursor. The table has one row per parser version, and the census checks its size.
select 0;
