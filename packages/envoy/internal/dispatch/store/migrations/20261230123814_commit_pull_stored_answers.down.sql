drop table if exists github_send_allowances;
-- Earlier texts of this migration made commit_pull_read_minutes in place of github_send_allowances,
-- and one made commit_pull_read_installations too; a database that ran such a text keeps those tables.
drop table if exists commit_pull_read_minutes;
drop table if exists commit_pull_read_installations;
