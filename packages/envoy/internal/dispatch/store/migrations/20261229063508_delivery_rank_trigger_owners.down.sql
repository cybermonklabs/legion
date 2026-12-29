-- Run by hand. The writes that fire these triggers then need the right of their login on each table that the functions
-- read and write, and pass over the projects that it does not see.
alter function public.delivery_rank_issue_revision() security invoker;
alter function public.delivery_rank_issue_revision() reset search_path;
grant execute on function public.delivery_rank_issue_revision() to public;
alter function public.delivery_rank_link_revision() security invoker;
alter function public.delivery_rank_link_revision() reset search_path;
grant execute on function public.delivery_rank_link_revision() to public;
alter function public.delivery_rank_setting_revision() security invoker;
alter function public.delivery_rank_setting_revision() reset search_path;
grant execute on function public.delivery_rank_setting_revision() to public;
alter function public.delivery_rank_visibility_revision() security invoker;
alter function public.delivery_rank_visibility_revision() reset search_path;
grant execute on function public.delivery_rank_visibility_revision() to public;
alter function public.delivery_rank_queue_inputs() security invoker;
alter function public.delivery_rank_queue_inputs() reset search_path;
grant execute on function public.delivery_rank_queue_inputs() to public;
alter function public.delivery_rank_commit_inputs() security invoker;
alter function public.delivery_rank_commit_inputs() reset search_path;
grant execute on function public.delivery_rank_commit_inputs() to public;
alter function public.delivery_rank_advance_issue(text) reset search_path;
grant execute on function public.delivery_rank_advance_issue(text) to public;
alter function public.delivery_rank_advance_project(text) reset search_path;
grant execute on function public.delivery_rank_advance_project(text) to public;
alter function public.delivery_rank_order_projects(text[]) reset search_path;
grant execute on function public.delivery_rank_order_projects(text[]) to public;
delete from schema_migrations where version = 20261229063508;
