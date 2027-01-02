-- 20270102150003_pull_request_former_heads_gone.up.sql: pull_request_former_heads goes. Its replaced commits stand in pull_request_item_heads.
--
-- Its foreign key goes with it and stops the reads of pull_request_heads too, which is seldom free. So the file waits for that
-- table alone, and takes the other one only if it is free.
--
-- No .down.sql: pull_request_item_heads has each replaced commit, and no release that runs reads this table.
set local lock_timeout = '500ms';
lock table public.pull_request_heads in access exclusive mode;
lock table public.pull_request_former_heads in access exclusive mode nowait;
drop trigger pull_request_former_heads_close on public.pull_request_heads;
-- The release with 20270102081213 stopped using pull_request_former_heads.
-- squawk-ignore ban-drop-table
drop table public.pull_request_former_heads;
-- squawk-ignore ban-drop-function
drop function public.pull_request_former_heads_close();
-- squawk-ignore ban-drop-function
drop function public.pull_request_former_heads_item_heads();
-- squawk-ignore ban-drop-function
drop function public.pull_request_former_heads_to_items();
-- squawk-ignore ban-drop-function
drop function public.pull_request_former_heads_apart();
-- squawk-ignore ban-drop-function
drop function public.check_scope_owe_former_head();
-- squawk-ignore ban-drop-function
drop function public.check_states_owe_former_head();
