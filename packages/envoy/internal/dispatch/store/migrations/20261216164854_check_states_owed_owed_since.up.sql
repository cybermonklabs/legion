-- owed_since: when the oldest mark a row of check_states_owed holds was merged into it. The wait of
-- a test handoff compares it with the time the wait began (api's awaitCheckStatesSettled), so a row
-- that took a mark after that time is not waited for, while a mark merged into a row the wait
-- already waits on keeps the wait on. A row this migration finds takes the time it runs.
--
-- now() is not volatile, so Postgres stores the default once in the catalog and the add rewrites no
-- row: it takes ACCESS EXCLUSIVE on check_states_owed for the catalog write alone. The release
-- before neither reads nor writes the column, and each row it inserts takes the default.
alter table check_states_owed add column owed_since timestamptz not null default now();
