-- asked_by says which agent of a person asked a question of the command bar: 'session <id>' for an agent's session,
-- 'token <id>' for a personal token (agent_tokens.id, which is no secret). Every personal token of a person writes as the
-- same author, so the author of a row does not tell them apart. It is null where the person asked at their own sign-in,
-- and in a row that the release before wrote, which does not know the column.
--
-- Both tables are locked at once or not at all, so that no question or run waits for one while this holds the other.
set local lock_timeout = '3s';
lock table going_runs, going_requests in access exclusive mode nowait;
alter table going_runs add column asked_by text;
alter table going_requests add column asked_by text;
grant select (asked_by) on going_runs, going_requests to dispatch_reader;
