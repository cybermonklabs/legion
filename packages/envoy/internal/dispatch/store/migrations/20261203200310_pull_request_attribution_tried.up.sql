-- 20261203200310_pull_request_attribution_tried.up.sql
--
-- When the reconcile's attribution step last ended a turn of a pull request with no holder, for a
-- reason of the pull request itself:
--
--   delivery_pull_requests.attribution_tried_at
--                      the time that turn ended: at a pair GitHub's compare could not answer in a
--                      repository read to hold the deploy's commit, at the turn's bound of GitHub
--                      calls, or with every candidate deploy answering that its commit does not
--                      hold the merge commit. A turn that ends at a failure of the repository, or
--                      at the end of the pass's calls, does not set it. Null where no turn has
--                      ended so. The step's listing alone reads it: within each repository, a pull
--                      request whose turn ended so goes behind every pull request not tried since,
--                      so those no turn can attribute take turns
--                      (delivery.Reconcile.reconcileDeployAttribution). A row of
--                      pull_request_deploys ends the pull request's listing, whatever the column
--                      holds.
--
-- delivery_pull_requests_changed, as 20261130131125 left it, is replaced with
-- attribution_tried_at beside the three columns it already ignores, so a write of the column logs
-- no change of the row for the views, which do not read it; a write of any other column still
-- does.
--
-- A nullable column with no default writes the catalog alone and rewrites no row: the ALTER holds
-- ACCESS EXCLUSIVE on delivery_pull_requests for that write, until the commit. A function replaced
-- reads no row and locks no table. The writes of the release before this one fire the replaced
-- trigger, which logs what they change as before. Each of its inserts and updates of the table
-- names its columns and reads none of this one, except the repository rename pass's copy: that
-- copy's insert names no column and takes the whole row through jsonb, so it read and wrote this
-- column too, and a pull request moved to a new name kept its attribution_tried_at. A later
-- release removed the rename pass.
-- replaces: 20261203200310_pull_request_attribution_tried.up.sql sha256:64d7bfb021e31c3e742b3d0dbf0990fe26c4d21da68f1ce6f2ffab0384c60d24
-- replaces: 20261203200310_pull_request_attribution_tried.up.sql sha256:3d852be87cabd2a105b1cab0ffb36c1b3d083697c2ad40303731adf5e9d9292d
-- replaces: 20261203200310_pull_request_attribution_tried.up.sql sha256:7e8dec2753a802506cb7e236ce2abaadfbfe40ee7e6e9fe608024fbd3b89576e
-- replaces: 20261203200310_pull_request_attribution_tried.up.sql sha256:3f772420014cb3b2872c7b7bf21a20360455641c84002ed958721d6ba3cb0a8e
--
-- The way back is an image rollback alone. By hand, with no process of this release serving:
--
-- alter table delivery_pull_requests drop column attribution_tried_at;
-- delete from schema_migrations where version = 20261203200310;
--
-- The replaced function can stay: once the column is dropped, the name it ignores is in no row.
alter table delivery_pull_requests add column attribution_tried_at timestamptz;

create or replace function delivery_pull_requests_changed() returns trigger language plpgsql as $$
declare
  ignored constant text[] := array['updated_at', 'attribution_checked_at', 'facts_refused_at', 'attribution_tried_at'];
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
