-- 20261216193501_dispatch_row_limited_role.up.sql — the role the read login is held by.
--
-- dispatch_row_limited is the policy role: it holds no privilege and owns nothing, and the read
-- login legion-dispatch-read@theorem-agent-infra.iam is a member of it (INHERIT TRUE, SET FALSE),
-- which theorem-labs/agent-infra's grants job makes (legion/dispatch-read.sh, and legion/README.md
-- "The policy role", at theorem-labs/agent-infra#12793). A restrictive select policy that names
-- the role is the only thing that hides a row from that login; a revoke from dispatch_app hides
-- nothing from it.
--
-- The role holds nothing on purpose. That grants job refuses to finish while the role holds a
-- privilege or owns an object — a pg_shdepend row of deptype 'a' or 'o' — and a policy that names
-- the role is no such row. store.TestThePolicyRoleHoldsNothing reads the same query after every
-- migration, so a later migration that grants the role anything fails in CI.
--
-- The role is made as that grants job makes it, `create role dispatch_row_limited nologin`, so it
-- is the same role whichever of the two makes it first. Its own INHERIT has no effect: the role is
-- a member of no role, which the grants job also holds, and what puts the read login under a
-- policy that names it is the login's membership, INHERIT TRUE.
--
-- The login needs no CREATEROLE once the role exists: Postgres checks CREATEROLE before it checks
-- whether a role exists, so the role is made only where pg_roles lacks it. A deployment whose
-- login lacks CREATEROLE makes the role beforehand, as envoy-infra's aws:Dispatch bootstrap does
-- (cmd/dispatch/README.md, "Database migrations"); duplicate_object covers a creator that makes
-- the role between the read and the create.
--
-- Each classed table's limited_reader policy (the migrations after this one) admits every row
-- until slice 11 gives the read login's rule wrappers their bodies, so this role changes nothing a
-- reader reads today.
--
-- This makes a role. It grants nothing, reads, rewrites and refuses no row. The release before
-- this one never names the role; rollback is an image rollback, which leaves the role in place,
-- holding nothing.
do $$
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_row_limited') then
    create role dispatch_row_limited nologin;
  end if;
exception
  when duplicate_object or unique_violation then
    null;
end
$$;
