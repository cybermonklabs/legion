set local lock_timeout = '500ms';
drop trigger pull_request_item_heads_value_lock on public.pull_request_item_heads;
drop trigger pull_request_items_value_lock on public.pull_request_items;
drop function public.pull_request_item_heads_value_lock();
drop function public.pull_request_items_value_lock();
