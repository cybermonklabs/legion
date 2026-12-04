-- 20261203134317 creates only functions and triggers on user_agent_state: it reads and rewrites
-- no existing row, and the pre-deploy census exempts it from the table-size limit.
select 0;
