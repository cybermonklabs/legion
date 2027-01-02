-- 20270102060007_drop_search_term_counts.up.sql: the older count of words goes, which search_word_counts and search_word_projects replace.
--
-- Both tables point to projects, so each drop takes ACCESS EXCLUSIVE on projects too, for a catalog-only change. One file
-- takes that lock once for both. At each try the migration first waits half a second at most for projects alone, and then
-- does not wait for the tables that go. So a read or write of a project queues behind it for half a second at most, and the
-- runner tries again where another transaction holds one of the three.
--
-- No .down.sql: no release at or above the rollback floor uses the tables.
set local lock_timeout = '500ms';
lock table public.projects in access exclusive mode;
lock table public.search_term_stats, public.search_term_totals in access exclusive mode nowait;
-- The release of cybermonklabs/legion#20148 stopped using search_term_stats.
-- squawk-ignore ban-drop-table
drop table public.search_term_stats;
-- The release of cybermonklabs/legion#20148 stopped using search_term_totals.
-- squawk-ignore ban-drop-table
drop table public.search_term_totals;
