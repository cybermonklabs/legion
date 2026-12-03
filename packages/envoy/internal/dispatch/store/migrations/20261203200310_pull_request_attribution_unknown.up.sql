-- 20261203200310_pull_request_attribution_unknown.up.sql
--
-- When a pull request's turn of the reconcile's attribution step last ended at a pair GitHub could
-- not answer in a repository it could read:
--
--   delivery_pull_requests.attribution_unknown_at
--                      the time that turn ended: GitHub's compare could not answer whether a
--                      candidate deploy's commit holds the pull request's merge commit, and the
--                      repository was read to hold that commit, so the failure is the pair's and
--                      the step stores nothing for it. Null where no turn has ended so. The step's
--                      listing alone reads it: within each repository, a pull request whose turn
--                      ended so goes behind every pull request not tried since, and those whose
--                      pairs fail take turns (delivery.Reconcile.reconcileDeployAttribution). A row
--                      of pull_request_deploys ends the pull request's listing, whatever the column
--                      holds.
--
-- delivery_pull_requests_changed, as 20261130131125 left it, is replaced with
-- attribution_unknown_at beside the three columns it already ignores, so a write of the column
-- logs no change of the row for the views, which do not read it; a write of any other column
-- still does.
--
-- A nullable column with no default writes the catalog alone and rewrites no row: the ALTER holds
-- ACCESS EXCLUSIVE on delivery_pull_requests for that write, until the commit. A function replaced
-- reads no row and locks no table. The release before this one names its columns in every insert
-- and update of the table and reads none of this one, and its writes run the replaced trigger,
-- which logs what they change as before. The repository rename pass copies a row through its
-- jsonb, every column included, so a pull request under a new name keeps its attribution_unknown_at.
-- The census answers 0.
--
-- The way back is an image rollback alone. By hand, with no process of this release serving:
--
-- alter table delivery_pull_requests drop column attribution_unknown_at;
-- delete from schema_migrations where version = 20261203200310;
--
-- The replaced function can stay: once the column is dropped, the name it ignores is in no row.
alter table delivery_pull_requests add column attribution_unknown_at timestamptz;

create or replace function delivery_pull_requests_changed() returns trigger language plpgsql as $$
declare
  ignored constant text[] := array['updated_at', 'attribution_checked_at', 'facts_refused_at', 'attribution_unknown_at'];
begin
  if tg_op = 'INSERT' then
    perform delivery_change_log('pull_request', null, new.repo, new.number::text, null, new.merged_at);
  elsif tg_op = 'DELETE' then
    perform delivery_change_log('pull_request', null, old.repo, old.number::text, old.merged_at, null);
  elsif (to_jsonb(old) - ignored) is distinct from (to_jsonb(new) - ignored) then
    perform delivery_change_log('pull_request', null, new.repo, new.number::text, old.merged_at, new.merged_at);
  end if;
  return null;
end $$;
