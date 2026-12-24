-- 20261223225503_delivery_pull_requests_whole_read.up.sql
--
-- The last of the three migrations that mark which stored rows a whole read of a pull request's
-- commits wrote (20261223225501 says which): it marks the attribution inputs of
-- delivery_pull_requests. It adds:
--
--   delivery_pull_requests.attribution_whole_read_at
--                        the marker of the delivery row's attribution inputs.
--
-- The release before this one keeps writing during the roll and names no marker, so a trigger
-- keeps it: delivery_pull_requests_whole_read clears the delivery row's marker on an update that
-- changes any of the eight input columns and leaves the marker as it was, and
-- delivery_pull_requests_changed ignores the marker. delivery_pull_requests_attribution_unread
-- takes a row with no marker, so the backfill reads again every stored row that is not partial and
-- not unfetchable; the release before's condition implies the new predicate, so every row it wants
-- is in the new index.
--
-- It changes delivery_pull_requests alone in its transaction, so it never holds one table's lock
-- while it waits for another's (20261223225501 says why). The column is nullable with no default,
-- a change to the catalog alone. The alter table takes ACCESS EXCLUSIVE on delivery_pull_requests,
-- which the runner's transaction holds to the commit.
--
-- An image rollback leaves the column, the trigger and the index: the release before names no
-- marker, so its write of other inputs clears it. The .down.sql restores the schema before this
-- migration; an operator runs it on a lasting rollback, after the down file of 20261223225504
-- and before those of 20261223225502 and 20261223225501.
alter table delivery_pull_requests add column attribution_whole_read_at timestamptz;

create function delivery_pull_requests_whole_read() returns trigger language plpgsql as $$
begin
  if new.attribution_whole_read_at is not distinct from old.attribution_whole_read_at
     and (new.attribution_title_keys, new.attribution_cited_issues, new.attribution_branch_keys,
          new.attribution_commit_keys, new.attribution_body_trailer_keys, new.attribution_commit_trailer_keys,
          new.attribution_head_repo, new.attribution_title_only_keys)
         is distinct from
         (old.attribution_title_keys, old.attribution_cited_issues, old.attribution_branch_keys,
          old.attribution_commit_keys, old.attribution_body_trailer_keys, old.attribution_commit_trailer_keys,
          old.attribution_head_repo, old.attribution_title_only_keys)
  then
    new.attribution_whole_read_at := null;
  end if;
  return new;
end $$;

create trigger delivery_pull_requests_whole_read before update on delivery_pull_requests
  for each row execute function delivery_pull_requests_whole_read();

create or replace function delivery_pull_requests_changed() returns trigger language plpgsql as $$
declare
  ignored constant text[] := array['updated_at', 'attribution_checked_at', 'facts_refused_at', 'attribution_tried_at',
    'attribution_gone_since', 'attribution_retry_after', 'attribution_whole_read_at'];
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
-- population's merged pull requests.
-- squawk-ignore require-concurrent-index-deletion
drop index delivery_pull_requests_attribution_unread;
-- squawk-ignore require-concurrent-index-creation
create index delivery_pull_requests_attribution_unread on delivery_pull_requests (merged_at desc)
  where (attribution_title_keys is null or attribution_body_trailer_keys is null or attribution_head_repo is null
    or attribution_title_only_keys is null or attribution_inputs_stale or attribution_whole_read_at is null)
    and not partial and unfetchable_at is null;
