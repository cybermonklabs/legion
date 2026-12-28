-- Run 20261228073539_issue_cancelled_closes_fill.down.sql first: its trigger writes this table.
-- Every row is derived from the issue.closed events, so dropping the table loses nothing.
drop table issue_cancelled_closes;
