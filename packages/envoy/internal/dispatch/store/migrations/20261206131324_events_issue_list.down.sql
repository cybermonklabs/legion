-- Run by hand, and only once no process of a release from 20261206131324 on serves the database:
-- that release's event insert writes events.issue_list and its reads of the log select it, so
-- each of them fails while the column is gone. The release before it names neither. The drop is
-- a catalog change that reads no row, and holds events ACCESS EXCLUSIVE for that alone.
alter table events drop column issue_list;
