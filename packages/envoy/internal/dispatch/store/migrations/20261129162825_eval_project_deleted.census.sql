-- Two indexes, neither unique, on eval_series and eval_readings, which refuse no row, and a trigger
-- on projects, with its function, that writes only when a project is deleted: nothing is refused
-- or rewritten.
select 0;
