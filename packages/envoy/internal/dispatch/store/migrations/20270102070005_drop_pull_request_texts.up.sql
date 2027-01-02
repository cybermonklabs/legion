-- 20270102070005_drop_pull_request_texts.up.sql
--
-- pull_request_texts held the title, the body and the commit messages of a pull request. No release wrote it, and no other
-- table holds its words. The changelog entry of this release has the query that shows that it is empty, to run before the
-- upgrade: this migration does not look.
--
-- The table points to pull_request_heads, so its drop takes ACCESS EXCLUSIVE on that table too, for a catalog-only change.
-- At each try the migration first waits 500 ms at most for pull_request_heads alone, and then does not wait for the table
-- that goes. So a read or write of a pull request queues behind it for 500 ms at most, and the runner tries again where
-- another transaction holds either.
--
-- The functions that read a pull request's keys out of the table's words go too: the table's trigger was their only caller.
--
-- No .down.sql: no release at or above the rollback floor uses the table.
set local lock_timeout = '500ms';
lock table public.pull_request_heads in access exclusive mode;
lock table public.pull_request_texts in access exclusive mode nowait;
-- No release used pull_request_texts, and legion-envoy-v79.0.0 has shipped.
-- squawk-ignore ban-drop-table
drop table public.pull_request_texts;
-- squawk-ignore ban-drop-function
drop function public.pull_request_texts_keys();
-- squawk-ignore ban-drop-function
drop function public.attribution_reading();
-- squawk-ignore ban-drop-function
drop function public.attribution_keys(text, text, text, text, text[]);
