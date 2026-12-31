-- Run this only once no process of the release that writes the column serves: its insert of a
-- related-item check names the column. An image rollback alone does not need this file.
alter table related_checks drop column cross_project_left_out;
