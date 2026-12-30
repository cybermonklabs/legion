-- Run by hand. The writes that fire these triggers then need the right of their login on each table that the functions
-- read and write, and pass over the projects that it does not see. The six stay closed to PUBLIC,
-- as 20261229060000 left them, so that nobody binds one to a table of its own before this migration runs again.
alter function public.delivery_rank_issue_revision() security invoker;
alter function public.delivery_rank_issue_revision() reset search_path;
alter function public.delivery_rank_link_revision() security invoker;
alter function public.delivery_rank_link_revision() reset search_path;
alter function public.delivery_rank_setting_revision() security invoker;
alter function public.delivery_rank_setting_revision() reset search_path;
alter function public.delivery_rank_visibility_revision() security invoker;
alter function public.delivery_rank_visibility_revision() reset search_path;
alter function public.delivery_rank_queue_inputs() security invoker;
alter function public.delivery_rank_queue_inputs() reset search_path;
alter function public.delivery_rank_commit_inputs() security invoker;
alter function public.delivery_rank_commit_inputs() reset search_path;
alter function public.delivery_rank_advance_issue(text) reset search_path;
grant execute on function public.delivery_rank_advance_issue(text) to public;
alter function public.delivery_rank_advance_project(text) reset search_path;
grant execute on function public.delivery_rank_advance_project(text) to public;
alter function public.delivery_rank_order_projects(text[]) reset search_path;
grant execute on function public.delivery_rank_order_projects(text[]) to public;
delete from schema_migrations where version = 20261229063508;
