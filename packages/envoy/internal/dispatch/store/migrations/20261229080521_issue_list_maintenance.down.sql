-- PUBLIC gets no trigger function back: 20261229060000_check_scope_trigger_owners took that right from each of them, so that
-- no other login can have its own table run one.
alter function public.events_issue_last_event_delete() security invoker reset search_path;
alter function public.events_issue_last_event_insert() security invoker reset search_path;
alter function public.events_issue_last_event_truncate() security invoker reset search_path;
alter function public.issue_folds_truncate() security invoker reset search_path;
alter function public.issue_folds_write() security invoker reset search_path;
alter function public.issues_never_appended_truncate() security invoker reset search_path;
alter function public.issues_never_appended_write() security invoker reset search_path;
