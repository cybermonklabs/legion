-- 20261223091214_ask_rewrites_copy.up.sql
--
-- The copy of each Ask Rewrite's side question to its comment column: ask_rewrites.question_comment
-- takes the question_message beside it (20261223091016), the same id, so release 1 reads the side
-- question as the comment it is. A row whose question_comment already holds it is not written.
--
-- It runs under the mirroring guard, so the rewrites' mirror (20261223091120) fires nothing back.
-- The update takes ROW EXCLUSIVE on ask_rewrites and the row lock of each row it writes, which a
-- base write of that rewrite waits on until this migration commits; the update reads each row it
-- writes as it stands once locked. Half a second, shorter than deadlock_timeout, makes a lock cycle
-- with a base transaction end as a lock timeout (55P03), which the runner retries within its budget
-- (internal/pgmigrate/doc.go). The release before this one reads question_message alone.
set local lock_timeout = '500ms';
select set_config('dispatch.mirroring', 'on', true);

update ask_rewrites set question_comment = question_message
where question_message is not null and question_comment is distinct from question_message;
