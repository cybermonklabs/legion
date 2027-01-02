-- 20270102003801_search_upkeep_issue_classes_closed.up.sql
-- No request calls search_upkeep_issue_classes: the report of search coverage reads as the tables' owner under a rule of
-- its route, the trigger function search_upkeep_truncated() runs as its owner, and every other caller (the search
-- upkeep's worker, its activation and its recount) reads or writes search_upkeep_issues, which no request may touch.
-- So dispatch_app has no right to execute it. Only the right of one function changes, which locks no table.
revoke execute on function public.search_upkeep_issue_classes(text[]) from dispatch_app;
