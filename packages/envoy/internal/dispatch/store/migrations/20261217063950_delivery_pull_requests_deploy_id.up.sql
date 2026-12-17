-- 20261217063950_delivery_pull_requests_deploy_id.up.sql
--
-- The deploy that shipped each merged pull request, on the pull request's own delivery row:
--
--   delivery_pull_requests.deploy_id
--                      the deploy pull_request_deploys attributes the pull request to (its
--                      deploy_id, for the row of the pull request's repository in lower case and
--                      its number), null while none is attributed. Every reader of a pull
--                      request's deploy reads it here: the delivery view, the measures, the
--                      waiting line, the issue.deployed event and the attribution step's listing.
--                      Its key is the pull request's, so it needs no row-security rule of its own.
--
-- pull_request_deploys stays, written beside this column, so the release before this one, which
-- reads it, reads every attribution while this one rolls. A row the release before inserts there
-- while this one rolls, or after an image rollback to it, reaches this column through
-- pull_request_deploys_copy, which sets the pull request's column in the insert's transaction;
-- and a delivery row inserted where pull_request_deploys already holds its pull request's
-- attribution (one deleted and written again, DeletePullRequest's provisional row) takes it
-- through delivery_pull_requests_deploy_id_copy, as the release before's join would read it. So the
-- column holds what pull_request_deploys holds for every pull request, whichever release wrote
-- either row; the next migration copies every row stored before.
--
-- delivery_pull_requests_changed, as 20261215043907 left it, is replaced with deploy_id beside the
-- columns it ignores: the attribution step logs the pull request's change itself, once, when it
-- stores the attribution (delivery.attributePullRequest), as it did when the attribution lived in
-- pull_request_deploys alone, so the copy and the fill log nothing a second time.
--
-- The foreign key is added NOT VALID: every row holds null when it is added, so there is nothing
-- to validate, and each row a later write sets is checked. A nullable column with no default is a
-- change to the catalog alone. The ALTERs and the trigger on delivery_pull_requests take ACCESS
-- EXCLUSIVE on it and SHARE ROW EXCLUSIVE on deploys, and the trigger on pull_request_deploys
-- SHARE ROW EXCLUSIVE there, each until the commit; the migration reads and rewrites no row. The release before names its
-- columns of delivery_pull_requests in every statement, so it serves beside this one unchanged.
-- Rollback is an image rollback.
alter table delivery_pull_requests add column deploy_id bigint;
alter table delivery_pull_requests
  add constraint delivery_pull_requests_deploy_id foreign key (deploy_id) references deploys (id) not valid;

create or replace function delivery_pull_requests_changed() returns trigger language plpgsql as $$
declare
  ignored constant text[] := array['updated_at', 'attribution_checked_at', 'facts_refused_at', 'attribution_tried_at',
    'attribution_gone_since', 'attribution_retry_after', 'deploy_id'];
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

create function pull_request_deploys_copy() returns trigger language plpgsql as $$
begin
  update delivery_pull_requests set deploy_id = new.deploy_id
  where lower(repo) = new.repo and number = new.number and deploy_id is distinct from new.deploy_id;
  return null;
end $$;

create trigger pull_request_deploys_copy after insert on pull_request_deploys
  for each row execute function pull_request_deploys_copy();

create function delivery_pull_requests_deploy_id_copy() returns trigger language plpgsql as $$
begin
  if new.deploy_id is null then
    select a.deploy_id into new.deploy_id from pull_request_deploys a where a.repo = lower(new.repo) and a.number = new.number;
  end if;
  return new;
end $$;

create trigger delivery_pull_requests_deploy_id_copy before insert on delivery_pull_requests
  for each row execute function delivery_pull_requests_deploy_id_copy();
