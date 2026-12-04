-- An ordinary, non-unique index refuses and rewrites no row. Its concurrent build does not hold
-- off ordinary reads or writes of spec_check_run_reads while it scans, whatever the table's size.
select 0;
