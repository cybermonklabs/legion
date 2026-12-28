drop trigger server_processes_require_spec_query_writer on public.server_processes;
drop function public.require_spec_query_writer();
drop table public.spec_query_writer_fence;
alter table public.spec_query_heads drop column fact_count;
