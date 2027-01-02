-- 20270102042000_session_rule_parallel_safe.down.sql: statements that ask the session rule run without parallel workers again.
alter function public.session_content_visible(text, jsonb) parallel unsafe;
alter function public.session_clause_visible(text, jsonb, boolean) parallel unsafe;
alter function public.user_threads_login(text) parallel unsafe;
alter function public.session_addressed_visible(text, jsonb) parallel unsafe;
delete from public.schema_migrations where version = '20270102042000';
