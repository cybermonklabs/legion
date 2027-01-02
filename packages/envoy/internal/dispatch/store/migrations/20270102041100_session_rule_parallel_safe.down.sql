-- 20270102041100_session_rule_parallel_safe.down.sql: statements that ask the session rule run without parallel workers again.
alter function public.session_addressed_visible(text, jsonb) parallel unsafe;
alter function public.session_content_visible(text, jsonb) parallel unsafe;
alter function public.session_clause_visible(text, jsonb, boolean) parallel unsafe;
delete from public.schema_migrations where version = '20270102041100';
