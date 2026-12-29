-- Apply only after every serving process runs events.LogWaker, which wakes
-- readers after commit and checks standing search queue rows every 500 ms.
-- The queue-filling triggers and functions remain in place.
-- The timeout bounds lock acquisition, not the granted lock through commit.
set local lock_timeout = '1s';

drop trigger if exists search_items_queue_notify on public.search_items_queue;
drop function if exists public.search_items_queue_notify();
