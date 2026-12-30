-- Puts the six functions of 3-workers.sql back as the migrations leave them: with no mark, which is parallel unsafe.
begin;
alter function public.user_threads_login(text) parallel unsafe;
alter function public.title_lexemes(text) parallel unsafe;
alter function public.search_vector(text,text) parallel unsafe;
alter function public.issue_search_vector(text,text,text) parallel unsafe;
alter function public.session_clause_visible(text,jsonb,boolean) parallel unsafe;
alter function public.session_content_visible(text,jsonb) parallel unsafe;
commit;
