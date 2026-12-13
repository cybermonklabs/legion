-- 20261212195902_rule_project_grants.up.sql - execute revokes and grants for copied-project
-- security-definer functions.
--
-- dispatch_rule_project_writing() is volatile security definer: it tries the shared copy gate and
-- locks the owner-only earlier-build mark. Revoking PUBLIC EXECUTE prevents a read-only login from
-- calling it while granting EXECUTE to dispatch_app lets the ordered refs writes and graphstore
-- checks call it under the request role.
--
-- priority_members_owe(text) is a security-definer writer that appends owed keys to owner-only
-- priority_member_projects_owed. Only owner-run trigger functions and system upkeep call it, so
-- PUBLIC loses EXECUTE and dispatch_app needs no grant.
--
-- dispatch_bm25_item_matches_for_projects is a stable read-only owner lookup called by correlated
-- BM25 search queries under dispatch_app; it keeps PUBLIC EXECUTE (reviewedPublicCalls) and
-- receives an explicit grant to dispatch_app beside dispatch_bm25_item_matches.
revoke execute on function public.dispatch_rule_project_writing() from public;
grant execute on function public.dispatch_rule_project_writing() to dispatch_app;

revoke execute on function public.dispatch_rule_project_lock_interval(text[], text[], text[], text[], text, text, text, text) from public;
grant execute on function public.dispatch_rule_project_lock_interval(text[], text[], text[], text[], text, text, text, text) to dispatch_app;

revoke execute on function public.priority_members_owe(text) from public;

grant execute on function public.dispatch_bm25_item_matches_for_projects(text, text, text, text, boolean, text[]) to dispatch_app;
