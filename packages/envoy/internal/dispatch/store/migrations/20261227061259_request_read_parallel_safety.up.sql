-- Function-local settings are restored at return; these functions neither change caller settings nor acquire writer locks.
alter function public.dispatch_projects_cover_all(text[]) parallel safe;
alter function public.dispatch_search_sees_every_project() parallel safe;
alter function public.dispatch_project_hidden_private(text, text[]) parallel safe;
alter function public.session_title_readable(text, jsonb) parallel safe;
alter function public.dispatch_search_items_policy() parallel safe;
alter function public.dispatch_search_condition_words(tsquery, integer, interval, jsonb) parallel safe;
alter function public.dispatch_search_project_share(text[]) parallel safe;
alter function public.dispatch_search_coverage(text) parallel safe;
alter function public.dispatch_session_reader_person(text, timestamptz, boolean) parallel safe;
alter function public.dispatch_writer_keys(jsonb, text, text, boolean, text, text) parallel safe;
alter function public.dispatch_title_writer_keys(jsonb, text, text, boolean, text, text) parallel safe;
