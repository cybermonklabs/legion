-- 20261202060032 adds one column to agent_tokens and one to agent_read_tokens, each with a stable
-- default that Postgres evaluates once and stores as the value every existing row reads, so the
-- migration rewrites no row and refuses none. It cannot name the columns, which do not exist when
-- the census is taken.
select 0;
