-- 20261203134319 builds a single non-unique concurrent index on user_agent_thread_dismissed: it
-- reads and rewrites no row inside a blocking table lock, and the pre-deploy census exempts it
-- from its table-size limit.
select 0;
