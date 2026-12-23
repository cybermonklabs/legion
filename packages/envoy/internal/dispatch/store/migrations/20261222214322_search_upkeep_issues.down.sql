drop trigger search_upkeep_issues_truncate on public.issues;
drop trigger search_upkeep_issues_update on public.issues;
drop trigger search_upkeep_issues_delete on public.issues;
drop trigger search_upkeep_issues_insert on public.issues;
drop function public.search_upkeep_truncated();
drop function public.search_upkeep_issue_classes(text[]);
drop function public.search_upkeep_issues_mark();
drop function public.search_upkeep_emit_issue_text(text[]);
drop function public.search_upkeep_touch_issues(text[]);
