drop trigger user_threads_item_time on public.user_threads;
drop function public.user_threads_item_time();
delete from public.schema_migrations where version = 20270101000500;
