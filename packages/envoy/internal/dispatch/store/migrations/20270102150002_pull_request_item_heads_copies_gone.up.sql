-- 20270102150002_pull_request_item_heads_copies_gone.up.sql: pull_request_item_heads loses the triggers that copied its replaced commits.
--
-- Their function does nothing since 20270102150001. The file stands alone, because to drop a trigger stops the reads of its table.
set local lock_timeout = '1s';
drop trigger pull_request_item_heads_to_former_insert on public.pull_request_item_heads;
drop trigger pull_request_item_heads_to_former_update on public.pull_request_item_heads;
-- squawk-ignore ban-drop-function
drop function public.pull_request_item_heads_to_former();
