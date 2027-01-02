-- 20270102060006_drop_search_term_queue.up.sql: the changes that the older count of words had still to take in go.
--
-- The rows are work for a refresh that no release at or above the rollback floor runs. search_word_counts and
-- search_word_projects hold the count that a search reads.
--
-- No .down.sql: no release at or above the rollback floor uses the table.
set local lock_timeout = '1s';
-- The release of cybermonklabs/legion#20148 stopped using search_term_queue.
-- squawk-ignore ban-drop-table
drop table public.search_term_queue;
