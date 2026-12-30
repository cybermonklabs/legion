-- None of the twelve functions had a setting of its own before the up file.
alter function public.check_scope_owe_applicability() security invoker reset search_path;
alter function public.check_scope_owe_document_version() security invoker reset search_path;
alter function public.check_scope_owe_former_head() security invoker reset search_path;
alter function public.check_scope_owe_head() security invoker reset search_path;
alter function public.check_scope_owe_link() security invoker reset search_path;
alter function public.check_scope_owe_window_repository() security invoker reset search_path;
alter function public.check_states_owe_issue_tree() security invoker reset search_path;
alter function public.check_states_owe_merge_basis() security invoker reset search_path;
alter function public.check_states_owe_project() security invoker reset search_path;
alter function public.check_states_owe_project_approval_requirement() security invoker reset search_path;
alter function public.check_states_owe_reparented_approval() security invoker reset search_path;
alter function public.check_states_owe_verification_approval() security invoker reset search_path;

delete from public.schema_migrations where version = 20261229060001;
