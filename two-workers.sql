-- Marks the six functions of the word ranking as safe for parallel workers. two-workers-undo.sql puts them back.
begin;
alter function public.user_threads_login(text) parallel safe;
alter function public.title_lexemes(text) parallel safe;
alter function public.search_vector(text,text) parallel safe;
alter function public.issue_search_vector(text,text,text) parallel safe;
alter function public.session_clause_visible(text,jsonb,boolean) parallel safe;
alter function public.session_content_visible(text,jsonb) parallel safe;
commit;
