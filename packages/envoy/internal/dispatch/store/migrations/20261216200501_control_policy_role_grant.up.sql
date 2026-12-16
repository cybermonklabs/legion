-- 20261216200501_control_policy_role_grant.up.sql — a control, never merged.
--
-- It grants EXECUTE on one function to dispatch_row_limited, so pg_shdepend holds a row of
-- deptype 'a' whose refobjid is that role. store.TestThePolicyRoleHoldsNothing must fail naming
-- the function, as A6c's grants job would.
grant execute on function public.dispatch_request_role() to dispatch_row_limited;
