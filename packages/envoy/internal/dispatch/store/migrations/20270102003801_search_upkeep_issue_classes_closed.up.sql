-- 20270102003801_search_upkeep_issue_classes_closed.up.sql
-- dispatch_app could execute search_upkeep_issue_classes for the report of search coverage alone. That report now reads
-- as the tables' owner under a rule of its route. The trigger function search_upkeep_truncated() runs as its owner, and
-- every other caller (the search upkeep's worker, its activation and its recount) reads or writes search_upkeep_issues,
-- which no request may touch. So no request calls the function any more, and dispatch_app loses the right. Only the
-- right of one function changes, which locks no table.
revoke execute on function public.search_upkeep_issue_classes(text[]) from dispatch_app;
