-- A planted fault of INFRA-7193's differential run (R3): the policy of check_results judges a row
-- by the issue of its check (check_issue_key) in place of the issue the result belongs to
-- (issue_key), the wrong one of two issue columns. A check result whose check is another
-- project's issue is then read by a viewer who sees that project and not the result's own.
-- TestRowSecurityDifferentialRunCatchesAPolicyOnTheWrongColumn applies it to a scratch database;
-- wrong_column.patch plants the same fault in the migration that makes the policy.
alter policy viewer on public.check_results
	using ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_issue_visible(check_results.check_issue_key))
	with check ((select not dispatch_request_role())
		or (select dispatch_viewer_open() and not dispatch_viewer_private())
		or dispatch_issue_visible(check_results.check_issue_key));
