drop table commit_pull_read_minutes;
-- An earlier text of this migration also made commit_pull_read_installations, and a database that
-- ran that text keeps the table.
drop table if exists commit_pull_read_installations;
