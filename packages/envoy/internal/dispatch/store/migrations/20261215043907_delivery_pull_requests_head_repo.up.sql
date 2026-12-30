-- replaces: 20261215043907_delivery_pull_requests_head_repo.up.sql sha256:156e58b8637a2e048bc0462e70814e9a0fa9aefa91042ce8c8d7c86f4faa9102
-- replaces: 20261215043907_delivery_pull_requests_head_repo.up.sql sha256:56be2b6fd16558c8075ae22795211ac772875e6cdff325220ef0731847b9fbf9
alter table delivery_pull_requests add column attribution_head_repo text,
  add column attribution_gone_since timestamptz,
  add column attribution_retry_after timestamptz;
-- delivery_pull_requests_changed, as 20261203200310 left it, is replaced with the two back-off
-- columns beside the four it already ignores: a back-off and its clearing say nothing the views
-- read, and the change log is what the Delivery timeline's reads page by, so logging a row for
-- each would hand those reads work for a write no reader of theirs can see. A write of any other
-- column still logs its change.
create or replace function delivery_pull_requests_changed() returns trigger language plpgsql as $$
declare
  ignored constant text[] := array['updated_at', 'attribution_checked_at', 'facts_refused_at', 'attribution_tried_at',
    'attribution_gone_since', 'attribution_retry_after'];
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
-- The ALTER above already holds ACCESS EXCLUSIVE on the table until the commit, so a concurrent
-- drop or build would block nothing less, and neither can run inside this transaction, which the
-- ALTER needs to precede the build (the predicate names its column). The table holds the delivery
-- population's merged pull requests, thousands of rows.
-- squawk-ignore require-concurrent-index-deletion
drop index delivery_pull_requests_attribution_unread;
-- squawk-ignore require-concurrent-index-creation
create index delivery_pull_requests_attribution_unread on delivery_pull_requests (merged_at desc)
  where (attribution_title_keys is null or attribution_body_trailer_keys is null or attribution_head_repo is null
    or attribution_inputs_stale)
    and not partial and unfetchable_at is null;
