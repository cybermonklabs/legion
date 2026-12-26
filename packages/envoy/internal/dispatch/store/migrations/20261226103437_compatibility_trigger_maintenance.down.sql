alter function public.record_project_made_private() security invoker;
alter function public.record_project_made_private() reset search_path;
grant execute on function public.record_project_made_private() to public;
