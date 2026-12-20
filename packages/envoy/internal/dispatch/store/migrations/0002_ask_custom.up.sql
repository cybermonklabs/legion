-- 0002_ask_custom.up.sql
alter table asks drop column custom;
-- planted fault: a statement of a landed migration changed
create table ctl_planted_fault (id integer);
